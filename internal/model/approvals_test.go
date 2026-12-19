package model

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInternalProvider(t *testing.T) {
	var p ChangeProvider = internalProvider{}
	assert.Equal(t, "internal", p.Name())
}

func TestRequiredTeams(t *testing.T) {
	up := func(owner string, lifecycle *string) SnapshotEntry {
		return SnapshotEntry{Node: ImpactNode{ID: owner + "-node", Owner: owner, Lifecycle: lifecycle}, Distance: 1}
	}
	tests := []struct {
		name           string
		requesterTeams []string
		targetOwners   []string
		upstream       []SnapshotEntry
		want           []string
	}{
		{"no impact, requester owns the target", []string{"infra"}, []string{"infra"}, nil, []string{}},
		{"target owners and upstream owners, each once, sorted", []string{"infra"}, []string{"infra", "core", "core"},
			[]SnapshotEntry{up("shop", nil), up("orders", sp("active")), up("shop", sp("deprecated"))}, []string{"core", "orders", "shop"}},
		{"retired upstream nodes add nothing", nil, []string{"infra"},
			[]SnapshotEntry{up("legacy", sp("retired")), up("orders", sp("planned"))}, []string{"infra", "orders"}},
		{"a team with a retired and a live upstream node is required", nil, nil,
			[]SnapshotEntry{up("orders", sp("retired")), up("orders", nil)}, []string{"orders"}},
		{"every requester team is excluded, targets included", []string{"infra", "orders"}, []string{"infra"},
			[]SnapshotEntry{up("orders", nil), up("shop", nil)}, []string{"shop"}},
		{"unknown requester teams exclude none", nil, []string{"infra"}, []SnapshotEntry{up("orders", nil)}, []string{"infra", "orders"}},
		{"a retired target still counts", []string{"x"}, []string{"legacy"}, nil, []string{"legacy"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, requiredTeams(tt.requesterTeams, tt.targetOwners, tt.upstream))
		})
	}
}

func TestCheckDecisionTeam(t *testing.T) {
	assert.Nil(t, checkDecisionTeam(ChangeRequestDecision{As: ApproverTeam, Team: sp("orders")}))
	assert.Nil(t, checkDecisionTeam(ChangeRequestDecision{As: ApproverCab}))
	assert.Equal(t, ValidationErrors{{Location: "body.team", Message: "required when as is team"}},
		checkDecisionTeam(ChangeRequestDecision{As: ApproverTeam}))
	assert.Equal(t, ValidationErrors{{Location: "body.team", Message: "must be absent when as is cab"}},
		checkDecisionTeam(ChangeRequestDecision{As: ApproverCab, Team: sp("orders")}))
}

func TestMayDecide(t *testing.T) {
	ordersEditor := Actor{Subject: "orders-sub", Kind: "user", Editor: true, Teams: []string{"orders"}}
	ordersViewer := Actor{Subject: "orders-viewer-sub", Kind: "user", Teams: []string{"orders"}}
	cab := Actor{Subject: "cab-sub", Kind: "user", Cab: true}
	admin := Actor{Subject: "admin-sub", Kind: "user", Admin: true, Editor: true}
	requester := Actor{Subject: "req-sub", Kind: "user", Editor: true, Cab: true, Teams: []string{"orders"}}
	service := Actor{Subject: "arch-ci-orders", Kind: "service", Editor: true, Cab: true, Teams: []string{"orders"}}
	asTeam := ChangeRequestDecision{As: ApproverTeam, Team: sp("orders")}
	asCab := ChangeRequestDecision{As: ApproverCab}
	tests := []struct {
		name  string
		actor Actor
		in    ChangeRequestDecision
		want  string
	}{
		{"editor of the team", ordersEditor, asTeam, ""},
		{"editor of another team", ordersEditor, ChangeRequestDecision{As: ApproverTeam, Team: sp("shop")}, "requires an editor of team shop"},
		{"viewer of the team", ordersViewer, asTeam, "requires an editor of team orders"},
		{"editor without cab as the CAB", ordersEditor, asCab, "requires the cab role"},
		{"cab member", cab, asCab, ""},
		{"cab member for a team", cab, asTeam, "requires an editor of team orders"},
		{"admin as the CAB", admin, asCab, "requires the cab role"},
		{"admin for a team it is not in", admin, asTeam, "requires an editor of team orders"},
		{"requester as a team", requester, asTeam, "the requester can't decide on their own change request"},
		{"requester as the CAB", requester, asCab, "the requester can't decide on their own change request"},
		{"service account as a team", service, asTeam, "service accounts can't decide"},
		{"service account as the CAB", service, asCab, "service accounts can't decide"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := mayDecide(tt.actor, "req-sub", tt.in)
			if tt.want == "" {
				assert.NoError(t, err)
				return
			}
			var forbidden *ApprovalForbiddenError
			require.ErrorAs(t, err, &forbidden)
			assert.Equal(t, tt.want, forbidden.Error())
		})
	}
}

func TestCheckDecision(t *testing.T) {
	decided := func(team string, status string) RequiredApproval {
		a := pendingApproval(ApproverTeam, sp(team))
		a.Status = status
		return a
	}
	cab := pendingApproval(ApproverCab, nil)
	allDecided := []RequiredApproval{cab, decided("orders", DecisionApprove), decided("shop", DecisionApproveWithConditions)}
	shopPending := []RequiredApproval{cab, decided("orders", DecisionApprove), pendingApproval(ApproverTeam, sp("shop"))}
	shopObjects := []RequiredApproval{cab, decided("orders", DecisionApprove), decided("shop", DecisionReject)}
	team := func(t, decision string, conditions []string, reason *string) ChangeRequestDecision {
		return ChangeRequestDecision{As: ApproverTeam, Team: sp(t), Decision: decision, Conditions: conditions, Reason: reason}
	}
	asCab := func(decision string, conditions []string, reason *string) ChangeRequestDecision {
		return ChangeRequestDecision{As: ApproverCab, Decision: decision, Conditions: conditions, Reason: reason}
	}
	tests := []struct {
		name           string
		in             ChangeRequestDecision
		approvals      []RequiredApproval
		wantConditions []string
		wantReason     *string
		wantErrors     []string
	}{
		{"team approve", team("orders", DecisionApprove, nil, nil), allDecided, []string{}, nil, nil},
		{"team not required", team("billing", DecisionApprove, nil, nil), allDecided, []string{}, nil,
			[]string{"body.team: team is not a required approver"}},
		{"conditions trimmed", team("shop", DecisionApproveWithConditions, []string{" After 18:00 ", "Notify"}, nil), allDecided,
			[]string{"After 18:00", "Notify"}, nil, nil},
		{"conditions missing", team("shop", DecisionApproveWithConditions, nil, nil), allDecided, []string{}, nil,
			[]string{"body.conditions: at least one condition is required"}},
		{"conditions with approve", team("shop", DecisionApprove, []string{"x"}, nil), allDecided, []string{}, nil,
			[]string{"body.conditions: only allowed with approve_with_conditions"}},
		{"blank condition", team("shop", DecisionApproveWithConditions, []string{"ok", "  "}, nil), allDecided, []string{"ok", ""}, nil,
			[]string{"body.conditions[1]: must not be blank"}},
		{"reject without a reason", team("shop", DecisionReject, nil, sp("  ")), allDecided, []string{}, nil,
			[]string{"body.reason: a reason is required"}},
		{"reject with a reason", team("shop", DecisionReject, nil, sp(" Peak season ")), allDecided, []string{}, sp("Peak season"), nil},
		{"optional reason kept", team("orders", DecisionApprove, nil, sp("fine")), allDecided, []string{}, sp("fine"), nil},
		{"CAB approve with every team decided", asCab(DecisionApprove, nil, nil), allDecided, []string{}, nil, nil},
		{"CAB approve while a team is pending", asCab(DecisionApprove, nil, nil), shopPending, []string{}, nil,
			[]string{"body.reason: a reason is required"}},
		{"CAB approve while a team objects", asCab(DecisionApproveWithConditions, []string{"x"}, nil), shopObjects, []string{"x"}, nil,
			[]string{"body.reason: a reason is required"}},
		{"CAB approve with a reason while a team is pending", asCab(DecisionApprove, nil, sp("urgent")), shopPending, []string{}, sp("urgent"), nil},
		{"team approve while another is pending needs no reason", team("orders", DecisionApprove, nil, nil), shopPending, []string{}, nil, nil},
		{"every error", team("billing", DecisionReject, []string{"x"}, nil), allDecided, []string{}, nil,
			[]string{"body.team: team is not a required approver", "body.conditions: only allowed with approve_with_conditions",
				"body.reason: a reason is required"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, conditions, reason, errs := checkDecision(tt.in, tt.approvals)
			assert.Equal(t, tt.wantConditions, conditions)
			assert.Equal(t, tt.wantReason, reason)
			var got []string
			for _, e := range errs {
				got = append(got, e.Error())
			}
			assert.Equal(t, tt.wantErrors, got)
		})
	}
}

func TestCheckDecisionBefore(t *testing.T) {
	orders := pendingApproval(ApproverTeam, sp("orders"))
	orders.Status = DecisionApprove
	before, _, _, _ := checkDecision(ChangeRequestDecision{As: ApproverTeam, Team: sp("orders"), Decision: DecisionReject, Reason: sp("r")},
		[]RequiredApproval{pendingApproval(ApproverCab, nil), orders})
	assert.Equal(t, orders, before, "the team's current entry")
	before, _, _, _ = checkDecision(ChangeRequestDecision{As: ApproverCab, Decision: DecisionReject, Reason: sp("r")},
		[]RequiredApproval{pendingApproval(ApproverCab, nil), orders})
	assert.Equal(t, pendingApproval(ApproverCab, nil), before)
}

func TestDecisionStatus(t *testing.T) {
	tests := []struct {
		as, decision, want string
	}{
		{ApproverTeam, DecisionApprove, ""},
		{ApproverTeam, DecisionReject, ""},
		{ApproverCab, DecisionApprove, CRApproved},
		{ApproverCab, DecisionApproveWithConditions, CRApproved},
		{ApproverCab, DecisionReject, CRRejected},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, decisionStatus(ChangeRequestDecision{As: tt.as, Decision: tt.decision}), tt.as+" "+tt.decision)
	}
}

func TestDecidedApprovalAndConditions(t *testing.T) {
	at := time.Date(2027, 1, 10, 8, 0, 0, 0, time.UTC)
	cab, err := decidedApproval(pendingApproval(ApproverCab, nil), DecisionApproveWithConditions, []byte(`["Deploy after 18:00"]`),
		sp("urgent"), sp("cab-sub"), sp("cab"), &at)
	require.NoError(t, err)
	orders, err := decidedApproval(pendingApproval(ApproverTeam, sp("orders")), DecisionApproveWithConditions,
		[]byte(`["Notify on-call","Freeze writes"]`), nil, sp("orders-sub"), sp("orders-editor"), &at)
	require.NoError(t, err)
	shop, err := decidedApproval(pendingApproval(ApproverTeam, sp("shop")), DecisionReject, []byte(`[]`), sp("Peak season"),
		sp("shop-sub"), sp("shop-editor"), &at)
	require.NoError(t, err)

	assert.Equal(t, []ApprovalCondition{{ID: "team-orders-1", Text: "Notify on-call"}, {ID: "team-orders-2", Text: "Freeze writes"}}, orders.Conditions)
	assert.Equal(t, []ApprovalCondition{}, shop.Conditions)
	assert.Equal(t, DecisionReject, shop.Status)
	assert.Equal(t, sp("Peak season"), shop.Reason)

	assert.Equal(t, []CRCondition{
		{ID: "cab-1", Text: "Deploy after 18:00", SetBy: "cab", As: ApproverCab},
		{ID: "team-orders-1", Text: "Notify on-call", SetBy: "orders-editor", As: ApproverTeam, Team: sp("orders")},
		{ID: "team-orders-2", Text: "Freeze writes", SetBy: "orders-editor", As: ApproverTeam, Team: sp("orders")},
	}, crConditions([]RequiredApproval{cab, orders, shop, pendingApproval(ApproverTeam, sp("web"))}))
	assert.Equal(t, []CRCondition{}, crConditions(nil))
}

func TestDecisionErrors(t *testing.T) {
	assert.Equal(t, "the CAB has decided or the change request is not submitted", ErrDecisionClosed.Error())
}
