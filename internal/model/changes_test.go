package model

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func impactEntry(id, owner string, distance int, criticality *string) ImpactEntry {
	return ImpactEntry{
		Node:     ImpactNode{ID: id, Kind: "application", Type: "service", Name: id, Owner: owner, Tags: []string{}, Criticality: criticality},
		Distance: distance,
		Via:      []string{"ignored"},
	}
}

func sp(s string) *string { return &s }

func TestMergeImpacts(t *testing.T) {
	type reached struct {
		ID       string
		Distance int
	}
	ids := func(entries []SnapshotEntry) []reached {
		out := []reached{}
		for _, e := range entries {
			out = append(out, reached{e.Node.ID, e.Distance})
		}
		return out
	}
	tests := []struct {
		name         string
		targets      []string
		impacts      []Impact
		wantUp       []reached
		wantDown     []reached
		wantByTeam   map[string]ImpactCount
		wantCounts   CriticalityCounts
		wantHighest  *string
		wantNoTarget bool
	}{
		{
			name:        "no impact",
			targets:     []string{"a"},
			impacts:     []Impact{{}},
			wantUp:      []reached{},
			wantDown:    []reached{},
			wantByTeam:  map[string]ImpactCount{},
			wantHighest: nil,
		},
		{
			name:    "one target",
			targets: []string{"a"},
			impacts: []Impact{{
				Upstream:   []ImpactEntry{impactEntry("u1", "shop", 1, sp("high")), impactEntry("u2", "shop", 2, nil)},
				Downstream: []ImpactEntry{impactEntry("d1", "platform", 1, sp("critical"))},
			}},
			wantUp:      []reached{{"u1", 1}, {"u2", 2}},
			wantDown:    []reached{{"d1", 1}},
			wantByTeam:  map[string]ImpactCount{"shop": {Upstream: 2}, "platform": {Downstream: 1}},
			wantCounts:  CriticalityCounts{High: 1, NotSet: 1},
			wantHighest: sp("high"),
		},
		{
			name:    "shortest distance over all targets, ordered by (distance, id)",
			targets: []string{"a", "b"},
			impacts: []Impact{
				{Upstream: []ImpactEntry{impactEntry("x", "shop", 1, nil), impactEntry("y", "shop", 3, sp("low"))}},
				{Upstream: []ImpactEntry{impactEntry("w", "core", 2, sp("medium")), impactEntry("y", "shop", 1, sp("low"))}},
			},
			wantUp:      []reached{{"x", 1}, {"y", 1}, {"w", 2}},
			wantDown:    []reached{},
			wantByTeam:  map[string]ImpactCount{"shop": {Upstream: 2}, "core": {Upstream: 1}},
			wantCounts:  CriticalityCounts{Medium: 1, Low: 1, NotSet: 1},
			wantHighest: sp("medium"),
		},
		{
			name:    "targets are never listed",
			targets: []string{"a", "b"},
			impacts: []Impact{
				{Upstream: []ImpactEntry{impactEntry("b", "shop", 1, sp("critical"))}, Downstream: []ImpactEntry{impactEntry("b", "shop", 2, nil)}},
				{Downstream: []ImpactEntry{impactEntry("a", "orders", 1, nil), impactEntry("c", "orders", 2, nil)}},
			},
			wantUp:      []reached{},
			wantDown:    []reached{{"c", 2}},
			wantByTeam:  map[string]ImpactCount{"orders": {Downstream: 1}},
			wantCounts:  CriticalityCounts{},
			wantHighest: nil,
		},
		{
			name:    "a node on both sides counts on both; criticality counts the upstream side only",
			targets: []string{"a"},
			impacts: []Impact{{
				Upstream:   []ImpactEntry{impactEntry("c", "shop", 1, sp("low"))},
				Downstream: []ImpactEntry{impactEntry("c", "shop", 1, sp("low")), impactEntry("d", "shop", 1, sp("critical"))},
			}},
			wantUp:      []reached{{"c", 1}},
			wantDown:    []reached{{"c", 1}, {"d", 1}},
			wantByTeam:  map[string]ImpactCount{"shop": {Upstream: 1, Downstream: 2}},
			wantCounts:  CriticalityCounts{Low: 1},
			wantHighest: sp("low"),
		},
		{
			name:    "every criticality",
			targets: []string{"a"},
			impacts: []Impact{{Upstream: []ImpactEntry{
				impactEntry("n1", "t", 1, sp("low")), impactEntry("n2", "t", 1, sp("critical")), impactEntry("n3", "t", 1, sp("medium")),
				impactEntry("n4", "t", 1, sp("high")), impactEntry("n5", "t", 1, nil), impactEntry("n6", "t", 1, sp("critical")),
			}}},
			wantUp:      []reached{{"n1", 1}, {"n2", 1}, {"n3", 1}, {"n4", 1}, {"n5", 1}, {"n6", 1}},
			wantDown:    []reached{},
			wantByTeam:  map[string]ImpactCount{"t": {Upstream: 6}},
			wantCounts:  CriticalityCounts{Critical: 2, High: 1, Medium: 1, Low: 1, NotSet: 1},
			wantHighest: sp("critical"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := mergeImpacts(tt.targets, tt.impacts)
			assert.Equal(t, tt.wantUp, ids(got.Upstream))
			assert.Equal(t, tt.wantDown, ids(got.Downstream))
			assert.Equal(t, tt.wantByTeam, got.ByTeam)
			assert.Equal(t, tt.wantCounts, got.CriticalityCounts)
			assert.Equal(t, tt.wantHighest, got.HighestCriticality)
			assert.NotNil(t, got.Upstream)
			assert.NotNil(t, got.Downstream)
		})
	}
}

func TestMergeImpactsKeepsTheNode(t *testing.T) {
	retired := impactEntry("u", "shop", 2, sp("high"))
	retired.Node.Lifecycle = sp("retired")
	got := mergeImpacts([]string{"a"}, []Impact{{Upstream: []ImpactEntry{retired}}})
	require.Len(t, got.Upstream, 1)
	assert.Equal(t, SnapshotEntry{Node: retired.Node, Distance: 2}, got.Upstream[0], "node and distance, no via")
	assert.Equal(t, CriticalityCounts{High: 1}, got.CriticalityCounts, "a retired node counts like any other")
}

func TestCanMove(t *testing.T) {
	all := []string{CRDraft, CRSubmitted, CRApproved, CRRejected, CRImplemented, CRFailed, CRClosed, CRCancelled}
	allowed := map[[2]string]bool{
		{CRDraft, CRSubmitted}: true, {CRDraft, CRCancelled}: true,
		{CRSubmitted, CRApproved}: true, {CRSubmitted, CRRejected}: true, {CRSubmitted, CRDraft}: true, {CRSubmitted, CRCancelled}: true,
		{CRApproved, CRImplemented}: true, {CRApproved, CRFailed}: true, {CRApproved, CRCancelled}: true,
		{CRRejected, CRDraft}:     true,
		{CRImplemented, CRClosed}: true, {CRFailed, CRClosed}: true,
	}
	for _, from := range all {
		for _, to := range all {
			assert.Equal(t, allowed[[2]string{from, to}], canMove(from, to), "%s → %s", from, to)
		}
	}
}

func TestTransitionTargets(t *testing.T) {
	assert.Equal(t, []string{CRSubmitted, CRDraft, CRCancelled, CRImplemented, CRFailed, CRClosed}, CRTransitionTargets)
	tests := []struct {
		from, to string
		want     bool
	}{
		{CRDraft, CRSubmitted, true},
		{CRSubmitted, CRDraft, true},
		{CRRejected, CRDraft, true},
		{CRDraft, CRCancelled, true},
		{CRSubmitted, CRCancelled, true},
		{CRApproved, CRCancelled, true},
		{CRDraft, CRDraft, false},
		{CRSubmitted, CRSubmitted, false},
		{CRCancelled, CRDraft, false},
		{CRCancelled, CRSubmitted, false},
		{CRCancelled, CRCancelled, false},
		{CRClosed, CRDraft, false},
		{CRApproved, CRDraft, false},
		{CRApproved, CRImplemented, true},
		{CRApproved, CRFailed, true},
		{CRImplemented, CRClosed, true},
		{CRFailed, CRClosed, true},
		{CRSubmitted, CRImplemented, false},
		{CRSubmitted, CRFailed, false},
		{CRApproved, CRClosed, false},
		{CRCancelled, CRImplemented, false},
		{CRImplemented, CRFailed, false},
		{CRFailed, CRImplemented, false},
		{CRSubmitted, CRApproved, false},
		{CRSubmitted, CRRejected, false},
	}
	for _, from := range []string{CRClosed, CRCancelled} {
		for _, to := range CRTransitionTargets {
			tests = append(tests, struct {
				from, to string
				want     bool
			}{from, to, false})
		}
	}
	for _, tt := range tests {
		got := canMove(tt.from, tt.to) && slices.Contains(CRTransitionTargets, tt.to)
		assert.Equal(t, tt.want, got, "%s → %s", tt.from, tt.to)
	}
}

func TestChangePermissions(t *testing.T) {
	requester := Actor{Subject: "req-sub", Username: "req", Kind: "user", Editor: true, Teams: []string{"billing"}}
	targetEditor := Actor{Subject: "ed-sub", Kind: "user", Editor: true, Teams: []string{"orders"}}
	unrelated := Actor{Subject: "other-sub", Kind: "user", Editor: true, Teams: []string{"billing"}}
	admin := Actor{Subject: "admin-sub", Kind: "user", Admin: true, Editor: true}
	service := Actor{Subject: "arch-ci-orders", Kind: "service", Editor: true, Teams: []string{"orders"}}
	viewerRequester := Actor{Subject: "req-sub", Username: "req", Kind: "user", Teams: []string{"billing"}}
	viewerOfTarget := Actor{Subject: "viewer-sub", Kind: "user", Teams: []string{"orders"}}
	viewerService := Actor{Subject: "arch-ci-orders", Kind: "service", Teams: []string{"orders"}}
	tests := []struct {
		name       string
		actor      Actor
		owners     []string
		wantCreate bool
		wantChange bool
	}{
		{"requester of an unrelated team", requester, []string{"orders"}, false, true},
		{"editor of a target's team", targetEditor, []string{"shop", "orders"}, true, true},
		{"unrelated editor", unrelated, []string{"orders"}, false, false},
		{"admin", admin, []string{"orders"}, true, true},
		{"admin, every target deleted", admin, nil, true, true},
		{"deleted target grants nothing", targetEditor, nil, false, false},
		{"requester, every target deleted", requester, nil, false, true},
		{"service account of a target's team", service, []string{"orders"}, true, true},
		{"requester without the editor role", viewerRequester, []string{"orders"}, false, false},
		{"viewer of a target's team", viewerOfTarget, []string{"orders"}, true, false},
		{"service account without the editor role", viewerService, []string{"orders"}, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.wantCreate, mayCreateChange(tt.actor, tt.owners), "create")
			assert.Equal(t, tt.wantChange, mayChange(tt.actor, "req-sub", tt.owners), "update and transitions")
		})
	}
}

func TestCloseRule(t *testing.T) {
	tests := []struct {
		name  string
		actor Actor
		want  bool
	}{
		{"cab user", Actor{Subject: "cab-sub", Kind: "user", Cab: true}, true},
		{"cab viewer of a target's team", Actor{Subject: "cab-sub", Kind: "user", Cab: true, Teams: []string{"orders"}}, true},
		{"cab service account", Actor{Subject: "arch-ci-billing", Kind: "service", Cab: true, Editor: true, Teams: []string{"billing"}}, false},
		{"cab service account of a target's team", Actor{Subject: "arch-ci-orders", Kind: "service", Cab: true, Editor: true,
			Teams: []string{"orders"}}, true},
		{"plain viewer", Actor{Subject: "viewer-sub", Kind: "user"}, false},
		{"viewer requester", Actor{Subject: "req-sub", Kind: "user"}, false},
		{"editor requester", Actor{Subject: "req-sub", Kind: "user", Editor: true}, true},
		{"editor of a target's team", Actor{Subject: "ed-sub", Kind: "user", Editor: true, Teams: []string{"orders"}}, true},
		{"unrelated editor", Actor{Subject: "ed-sub", Kind: "user", Editor: true, Teams: []string{"billing"}}, false},
		{"admin", Actor{Subject: "admin-sub", Kind: "user", Admin: true, Editor: true}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, mayClose(tt.actor, "req-sub", []string{"orders"}))
		})
	}
}

func TestCheckAcknowledged(t *testing.T) {
	conditions := []CRCondition{{ID: "cab-1"}, {ID: "team-orders-1"}}
	tests := []struct {
		name       string
		ids        []string
		conditions []CRCondition
		want       []string
		wantErrs   ValidationErrors
	}{
		{"every condition", []string{"cab-1", "team-orders-1"}, conditions, []string{"cab-1", "team-orders-1"}, nil},
		{"in the order of the conditions", []string{"team-orders-1", "cab-1"}, conditions, []string{"cab-1", "team-orders-1"}, nil},
		{"no conditions, none sent", nil, []CRCondition{}, nil, nil},
		{"no conditions, empty list", []string{}, []CRCondition{}, nil, nil},
		{"one missing", []string{"cab-1"}, conditions, nil,
			ValidationErrors{{Location: "body.acknowledged_conditions", Message: "every condition must be acknowledged"}}},
		{"none sent", nil, conditions, nil,
			ValidationErrors{{Location: "body.acknowledged_conditions", Message: "every condition must be acknowledged"}}},
		{"unknown", []string{"cab-1", "team-orders-1", "cab-9"}, conditions, nil,
			ValidationErrors{{Location: "body.acknowledged_conditions[2]", Message: "unknown condition"}}},
		{"unknown on a CR without conditions", []string{"cab-1"}, []CRCondition{}, nil,
			ValidationErrors{{Location: "body.acknowledged_conditions[0]", Message: "unknown condition"}}},
		{"duplicate", []string{"cab-1", "cab-1", "team-orders-1"}, conditions, nil,
			ValidationErrors{{Location: "body.acknowledged_conditions[1]", Message: "duplicate condition"}}},
		{"duplicate and missing", []string{"cab-1", "cab-1"}, conditions, nil, ValidationErrors{
			{Location: "body.acknowledged_conditions", Message: "every condition must be acknowledged"},
			{Location: "body.acknowledged_conditions[1]", Message: "duplicate condition"},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, errs := checkAcknowledged(tt.ids, tt.conditions)
			if len(errs) > 0 {
				errs = sortErrors(errs)
			}
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantErrs, errs)
		})
	}
}

func TestTrimmedNote(t *testing.T) {
	assert.Nil(t, trimmedNote(nil))
	assert.Nil(t, trimmedNote(sp("   ")))
	assert.Equal(t, sp("Rolled back"), trimmedNote(sp(" Rolled back\n")))
}

func TestChangeForbiddenError(t *testing.T) {
	assert.Equal(t, "requires an editor of a team that owns a target, or an admin", (&ChangeForbiddenError{Create: true}).Error())
	assert.Equal(t, "requires the requester, an editor of a target's owner team, or an admin", (&ChangeForbiddenError{}).Error())
	assert.Equal(t, "requires the requester, an editor of a target's owner team, an admin, or the cab role",
		(&ChangeForbiddenError{Close: true}).Error())
}

func TestCheckFields(t *testing.T) {
	start := time.Date(2027, 1, 10, 8, 0, 0, 0, time.UTC)
	assert.Nil(t, checkPlanned(start, start.Add(time.Minute)))
	assert.Equal(t, ValidationErrors{{Location: "body.planned_end", Message: "must be after planned_start"}}, checkPlanned(start, start))
	assert.Equal(t, ValidationErrors{{Location: "body.planned_end", Message: "must be after planned_start"}}, checkPlanned(start, start.Add(-time.Hour)))

	assert.Nil(t, checkTargetList([]string{"a", "b"}))
	assert.Equal(t, ValidationErrors{{Location: "body.targets", Message: "duplicate target"}}, checkTargetList([]string{"a", "b", "a"}))
}

func TestSameChange(t *testing.T) {
	start := time.Date(2027, 1, 10, 8, 0, 0, 0, time.UTC)
	cur := ChangeRequest{
		Title: "t", Description: "d", Environment: "prod", Targets: []string{"a", "b"}, PlannedStart: start,
		PlannedEnd: start.Add(time.Hour), ImplementationPlan: "i", RollbackPlan: "r", ExternalRef: sp("JIRA-1"),
	}
	assert.True(t, sameChange(cur, applyChangePatch(cur, ChangeRequestPatch{})))
	inParis := start.In(time.FixedZone("CET", 3600))
	assert.True(t, sameChange(cur, applyChangePatch(cur, ChangeRequestPatch{
		Title: sp("t"), Targets: &[]string{"b", "a"}, PlannedStart: &inParis, ExternalRefSet: true, ExternalRef: sp("JIRA-1"),
	})), "same values in another order or zone")
	assert.False(t, sameChange(cur, applyChangePatch(cur, ChangeRequestPatch{ExternalRefSet: true})), "external_ref cleared")
	assert.False(t, sameChange(cur, applyChangePatch(cur, ChangeRequestPatch{Targets: &[]string{"a"}})))
	assert.False(t, sameChange(cur, applyChangePatch(cur, ChangeRequestPatch{RollbackPlan: sp("other")})))
}
