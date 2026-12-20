package model

import (
	"context"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/CliXiD/arch-api/internal/db/dbq"
)

// History returns one page of change_log rows matching f, newest first by (at, id). With
// Environment and ID it reads one node's rows and its edges' rows; deleted nodes and edges keep
// their rows, and an unknown node has none. Without them it reads every row ([SPEC-admin-06]).
func (s *Service) History(ctx context.Context, f HistoryFilter) (HistoryPage, error) {
	p, err := historyParams(f)
	if err != nil {
		return HistoryPage{}, err
	}
	var rows []dbq.ChangeLog
	if f.Environment != "" {
		rows, err = s.q.NodeHistory(ctx, dbq.NodeHistoryParams{
			Environment: f.Environment, NodeID: f.ID,
			Actor: p.Actor, Source: p.Source, FromAt: p.FromAt, ToAt: p.ToAt,
			Paged: p.Paged, CursorAt: p.CursorAt, CursorID: p.CursorID, RowLimit: p.RowLimit,
		})
	} else {
		rows, err = s.q.GlobalHistory(ctx, p)
	}
	if err != nil {
		return HistoryPage{}, err
	}
	out := HistoryPage{Items: make([]Change, 0, min(len(rows), f.Limit))}
	for i, r := range rows {
		if i == f.Limit {
			last := out.Items[len(out.Items)-1]
			next := encodeCursor(last.At.Format(time.RFC3339Nano), strconv.FormatInt(last.ID, 10))
			out.NextCursor = &next
			break
		}
		c, err := changeFrom(r)
		if err != nil {
			return HistoryPage{}, err
		}
		out.Items = append(out.Items, c)
	}
	return out, nil
}

// historyParams checks f's parameters together and returns the query's parameters. Its messages
// are fixed text: they never hold a value.
func historyParams(f HistoryFilter) (dbq.GlobalHistoryParams, error) {
	switch {
	case f.Environment != "" && f.ID == "":
		return dbq.GlobalHistoryParams{}, &ValidationError{Location: "query.id", Message: "id is required with environment"}
	case f.ID != "" && f.Environment == "":
		return dbq.GlobalHistoryParams{}, &ValidationError{Location: "query.environment", Message: "environment is required with id"}
	case f.Environment != "" && f.Entity != "node":
		return dbq.GlobalHistoryParams{}, &ValidationError{Location: "query.environment", Message: "environment and id need entity node"}
	}
	p := dbq.GlobalHistoryParams{
		Entity:   text(f.Entity),
		Actor:    text(f.Actor),
		Source:   text(f.Source),
		RowLimit: int32(f.Limit + 1), //nolint:gosec // the API bounds limit to 1..500
	}
	var err error
	if p.FromAt, err = historyTime("query.from", f.From); err != nil {
		return dbq.GlobalHistoryParams{}, err
	}
	if p.ToAt, err = historyTime("query.to", f.To); err != nil {
		return dbq.GlobalHistoryParams{}, err
	}
	if p.FromAt.Valid && p.ToAt.Valid && p.FromAt.Time.After(p.ToAt.Time) {
		return dbq.GlobalHistoryParams{}, &ValidationError{Location: "query.from", Message: "from must not be later than to"}
	}
	if f.Cursor != "" {
		at, rowID, err := decodeHistoryCursor(f.Cursor)
		if err != nil {
			return dbq.GlobalHistoryParams{}, err
		}
		p.Paged, p.CursorAt, p.CursorID = true, at, rowID
	}
	return p, nil
}

// historyTime parses an RFC 3339 date-time; empty is no bound.
func historyTime(location, s string) (pgtype.Timestamptz, error) {
	if s == "" {
		return pgtype.Timestamptz{}, nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return pgtype.Timestamptz{}, &ValidationError{Location: location, Message: "must be an RFC 3339 date-time"}
	}
	return pgtype.Timestamptz{Time: t, Valid: true}, nil
}

func decodeHistoryCursor(cursor string) (time.Time, int64, error) {
	invalid := &ValidationError{Location: "query.cursor", Message: "invalid cursor"}
	key, err := decodeCursor(cursor, 2)
	if err != nil {
		return time.Time{}, 0, err
	}
	at, err := time.Parse(time.RFC3339Nano, key[0])
	if err != nil {
		return time.Time{}, 0, invalid
	}
	id, err := strconv.ParseInt(key[1], 10, 64)
	if err != nil {
		return time.Time{}, 0, invalid
	}
	return at, id, nil
}

func changeFrom(r dbq.ChangeLog) (Change, error) {
	c := Change{
		ID: r.ID, At: r.At.UTC(), Actor: r.Actor, ActorName: r.ActorName, ActorKind: r.ActorKind, Source: r.Source,
		Entity: r.Entity, EntityKey: r.EntityKey, Action: r.Action,
	}
	var err error
	if r.Before != nil {
		if c.Before, err = object(r.Before); err != nil {
			return Change{}, err
		}
	}
	if r.After != nil {
		if c.After, err = object(r.After); err != nil {
			return Change{}, err
		}
	}
	return c, nil
}
