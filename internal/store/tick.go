package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

func (tx *Tx) ListActiveRuleClients(ctx context.Context) ([]ActiveRuleClient, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT
			r.id, COALESCE(r.name, ''), COALESCE(r.inbound_id, 0), r.email, r.factor_ppm, r.state,
			r.created_at, r.updated_at, r.activated_at, r.paused_at, r.disabled_at,
			s.rule_id, s.inbound_id, s.limited_only, s.include_disabled_clients, s.once, s.created_at, s.updated_at,
			rc.rule_id, rc.traffic_id, rc.inbound_id, rc.email,
			rc.last_up, rc.last_down,
			rc.rem_up, rc.rem_down, rc.missing_since, rc.updated_at
		FROM xui_factor_rules r
		INNER JOIN xui_factor_rule_clients rc ON rc.rule_id = r.id
		LEFT JOIN xui_factor_scopes s ON s.rule_id = r.id
		WHERE r.state = ?
		ORDER BY r.id, rc.traffic_id
	`, StateActive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var targets []ActiveRuleClient
	for rows.Next() {
		var target ActiveRuleClient
		var activatedAt, pausedAt, disabledAt, missingSince sql.NullInt64
		var scopeRuleID, scopeInboundID, scopeCreatedAt, scopeUpdatedAt sql.NullInt64
		var limitedOnly, includeDisabledClients, once sql.NullInt64
		if err := rows.Scan(
			&target.Rule.ID,
			&target.Rule.Name,
			&target.Rule.InboundID,
			&target.Rule.Email,
			&target.Rule.FactorPPM,
			&target.Rule.State,
			&target.Rule.CreatedAt,
			&target.Rule.UpdatedAt,
			&activatedAt,
			&pausedAt,
			&disabledAt,
			&scopeRuleID,
			&scopeInboundID,
			&limitedOnly,
			&includeDisabledClients,
			&once,
			&scopeCreatedAt,
			&scopeUpdatedAt,
			&target.Client.RuleID,
			&target.Client.TrafficID,
			&target.Client.InboundID,
			&target.Client.Email,
			&target.Client.LastUp,
			&target.Client.LastDown,
			&target.Client.RemUp,
			&target.Client.RemDown,
			&missingSince,
			&target.Client.UpdatedAt,
		); err != nil {
			return nil, err
		}
		target.Rule.ActivatedAt = nullablePtr(activatedAt)
		target.Rule.PausedAt = nullablePtr(pausedAt)
		target.Rule.DisabledAt = nullablePtr(disabledAt)
		attachScope(&target.Rule, scopeRuleID, scopeInboundID, limitedOnly, includeDisabledClients, once, scopeCreatedAt, scopeUpdatedAt)
		target.Client.MissingAt = nullablePtr(missingSince)
		targets = append(targets, target)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return targets, nil
}

func (tx *Tx) ClientTrafficByID(ctx context.Context, trafficID int64) (ClientTraffic, error) {
	return tx.clientTrafficByID(ctx, trafficID, "")
}

// LockClientTraffic reads a row before a counter update and keeps it locked
// until commit. On PostgreSQL the panel writes counters from several jobs that
// lock rows in their own order (local traffic, node sync), so waiting on a row
// could deadlock with them. A row the panel holds is reported as ErrLocked
// instead; its baseline stays put and the next tick factors the full delta.
// SQLite write transactions already exclude every other writer.
func (tx *Tx) LockClientTraffic(ctx context.Context, trafficID int64) (ClientTraffic, error) {
	if tx.driver != DriverPostgres {
		return tx.clientTrafficByID(ctx, trafficID, "")
	}
	current, err := tx.clientTrafficByID(ctx, trafficID, " FOR UPDATE SKIP LOCKED")
	if !errors.Is(err, ErrNotFound) {
		return current, err
	}
	if _, err := tx.clientTrafficByID(ctx, trafficID, ""); err != nil {
		return ClientTraffic{}, err
	}
	return ClientTraffic{}, ErrLocked
}

func (tx *Tx) clientTrafficByID(ctx context.Context, trafficID int64, lockClause string) (ClientTraffic, error) {
	row := tx.QueryRowContext(ctx, `
		SELECT id, inbound_id, `+enableAsIntExpr(tx.driver)+`, email, up, down, total
		FROM client_traffics
		WHERE id = ?
		LIMIT 1`+lockClause, trafficID)
	var c ClientTraffic
	if err := row.Scan(&c.ID, &c.InboundID, &c.Enable, &c.Email, &c.Up, &c.Down, &c.Total); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ClientTraffic{}, ErrNotFound
		}
		return ClientTraffic{}, err
	}
	return c, nil
}

func (tx *Tx) ListClientTraffics(ctx context.Context, filter ClientListFilter) ([]ClientTraffic, bool, error) {
	query := `
		SELECT id, inbound_id, ` + enableAsIntExpr(tx.driver) + `, email, up, down, total
		FROM client_traffics
		WHERE email <> ''`
	args := make([]any, 0, 2)
	if filter.InboundID != nil {
		query += " AND " + clientInboundMembership("client_traffics.email")
		args = append(args, *filter.InboundID)
	}
	query += " ORDER BY inbound_id, email, id"
	limit := filter.Limit
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit+1)
	}

	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	clients := make([]ClientTraffic, 0)
	for rows.Next() {
		var c ClientTraffic
		if err := rows.Scan(&c.ID, &c.InboundID, &c.Enable, &c.Email, &c.Up, &c.Down, &c.Total); err != nil {
			return nil, false, err
		}
		clients = append(clients, c)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	truncated := false
	if limit > 0 && len(clients) > limit {
		truncated = true
		clients = clients[:limit]
	}
	return clients, truncated, nil
}

func (tx *Tx) UpdateClientCountersCAS(ctx context.Context, current ClientTraffic, newUp, newDown int64) (bool, error) {
	result, err := tx.ExecContext(ctx, `
		UPDATE client_traffics
		SET up = ?, down = ?
		WHERE id = ?
			AND email = ?
			AND up = ?
			AND down = ?
	`, newUp, newDown, current.ID, current.Email, current.Up, current.Down)
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	switch rows {
	case 0:
		return false, nil
	case 1:
		return true, nil
	default:
		return false, fmt.Errorf("unsafe counter update matched %d rows", rows)
	}
}

func (tx *Tx) UpdateRuleClientBaseline(ctx context.Context, rc RuleClient) error {
	_, err := tx.ExecContext(ctx, `
		UPDATE xui_factor_rule_clients
		SET last_up = ?,
			last_down = ?,
			rem_up = ?,
			rem_down = ?,
			missing_since = NULL,
			updated_at = ?
		WHERE rule_id = ? AND traffic_id = ?
	`, rc.LastUp, rc.LastDown, rc.RemUp, rc.RemDown, rc.UpdatedAt, rc.RuleID, rc.TrafficID)
	return err
}

func (tx *Tx) RefreshActiveRuleClientBaselinesForTraffic(ctx context.Context, trafficID int64, email string, now int64) (int, error) {
	current, err := tx.ClientTrafficByID(ctx, trafficID)
	if err != nil {
		return 0, err
	}
	if current.Email != email {
		return 0, ErrNotFound
	}
	nodes, err := tx.SnapshotClientNodes(ctx, current.Email, now)
	if err != nil {
		return 0, err
	}
	result, err := tx.ExecContext(ctx, `
		UPDATE xui_factor_rule_clients
		SET inbound_id = ?,
			last_up = ?,
			last_down = ?,
			rem_up = 0,
			rem_down = 0,
			missing_since = NULL,
			updated_at = ?
		WHERE traffic_id = ?
			AND email = ?
			AND rule_id IN (
				SELECT id
				FROM xui_factor_rules
				WHERE state = ?
			)
	`, current.InboundID, current.Up, current.Down, now, trafficID, email, StateActive)
	if err != nil {
		return 0, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	if count > 0 {
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM xui_factor_rule_client_nodes
			WHERE traffic_id = ?
				AND rule_id IN (
					SELECT id
					FROM xui_factor_rules
					WHERE state = ?
				)
		`, trafficID, StateActive); err != nil {
			return 0, err
		}
		for _, node := range nodes {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO xui_factor_rule_client_nodes(
					rule_id, traffic_id, node_id, last_up, last_down, rem_up, rem_down, updated_at
				)
				SELECT id, ?, ?, ?, ?, 0, 0, ?
				FROM xui_factor_rules
				WHERE state = ?
			`, trafficID, node.NodeID, node.LastUp, node.LastDown, now, StateActive); err != nil {
				return 0, err
			}
		}
	}
	return int(count), nil
}

func (tx *Tx) MarkRuleClientMissing(ctx context.Context, ruleID, trafficID, now int64) error {
	_, err := tx.ExecContext(ctx, `
		UPDATE xui_factor_rule_clients
		SET missing_since = COALESCE(missing_since, ?),
			updated_at = ?
		WHERE rule_id = ? AND traffic_id = ?
	`, now, now, ruleID, trafficID)
	return err
}
