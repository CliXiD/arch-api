package model

import (
	"encoding/json"
	"time"

	"github.com/CliXiD/arch-api/internal/db/dbq"
)

// acknowledgement is who marked a CR implemented, confirming a condition was met, and when.
type acknowledgement struct {
	by, byName string
	at         time.Time
}

// crLogValue is what crHistory reads from a CR change_log row's before or after.
type crLogValue struct {
	Status                 string   `json:"status"`
	Note                   *string  `json:"note"`
	AcknowledgedConditions []string `json:"acknowledged_conditions"`
	Approval               *struct {
		As     string  `json:"as"`
		Reason *string `json:"reason"`
	} `json:"approval"`
}

// crHistory reads a CR's change_log rows, oldest first ([SPEC-change-management-10], -12). The
// create row is a draft entry; an update row that changes the status is an entry for the new
// status, with the transition's note or, for a CAB decision, its reason. Other rows (PATCH, team
// decisions) add none. The update row that marks the CR implemented acknowledges its
// acknowledged_conditions by condition id.
func crHistory(rows []dbq.ChangeRequestLogRow) ([]CRTimelineEntry, map[string]acknowledgement, error) {
	timeline := []CRTimelineEntry{}
	acks := map[string]acknowledgement{}
	for _, r := range rows {
		at := r.At.UTC()
		entry := CRTimelineEntry{At: at, By: r.Actor, ByName: r.ActorName}
		switch r.Action {
		case actionCreate:
			entry.Status = CRDraft
		case actionUpdate:
			var before, after crLogValue
			if err := json.Unmarshal(r.Before, &before); err != nil {
				return nil, nil, errInvalidJSON
			}
			if err := json.Unmarshal(r.After, &after); err != nil {
				return nil, nil, errInvalidJSON
			}
			if before.Status == after.Status {
				continue
			}
			entry.Status, entry.Note = after.Status, after.Note
			if after.Approval != nil && after.Approval.As == ApproverCab {
				entry.Note = after.Approval.Reason
			}
			if after.Status == CRImplemented {
				for _, id := range after.AcknowledgedConditions {
					acks[id] = acknowledgement{by: r.Actor, byName: r.ActorName, at: at}
				}
			}
		default:
			continue
		}
		timeline = append(timeline, entry)
	}
	return timeline, acks, nil
}
