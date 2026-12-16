package store

import (
	"context"
	"database/sql"
	"errors"
	"sort"
)

func (tx *Tx) inboundHasNodeID(ctx context.Context) (bool, error) {
	if tx.hasInboundNodeID != nil {
		return *tx.hasInboundNodeID, nil
	}
	cols, err := tx.tableColumns(ctx, "inbounds")
	if err != nil {
		return false, err
	}
	has := cols["node_id"]
	tx.hasInboundNodeID = &has
	return has, nil
}

func (tx *Tx) hasNodeTrafficTable(ctx context.Context) (bool, error) {
	if tx.hasNodeClientTraffic != nil {
		return *tx.hasNodeClientTraffic, nil
	}
	has, err := tx.TableExists(ctx, "node_client_traffics")
	if err != nil {
		return false, err
	}
	tx.hasNodeClientTraffic = &has
	return has, nil
}

func (s *Store) InboundHostNodeID(ctx context.Context, inboundID int64) (*int64, error) {
	var nodeID *int64
	err := s.WithReadTx(ctx, func(tx *Tx) error {
		var err error
		nodeID, err = tx.InboundHostNodeID(ctx, inboundID)
		return err
	})
	return nodeID, err
}

func (tx *Tx) InboundHostNodeID(ctx context.Context, inboundID int64) (*int64, error) {
	hasNodeID, err := tx.inboundHasNodeID(ctx)
	if err != nil {
		return nil, err
	}
	if !hasNodeID {
		return nil, nil
	}
	var nodeID sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT node_id FROM inbounds WHERE id = ? LIMIT 1`, inboundID).Scan(&nodeID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return nullablePtr(nodeID), nil
}

func (tx *Tx) ListClientInboundRefs(ctx context.Context, email string) ([]ClientInboundRef, error) {
	hasNodeID, err := tx.inboundHasNodeID(ctx)
	if err != nil {
		return nil, err
	}
	query := `
		SELECT ci.inbound_id
		FROM clients c
		INNER JOIN client_inbounds ci ON ci.client_id = c.id
		WHERE c.email = ?
		ORDER BY ci.inbound_id`
	if hasNodeID {
		query = `
			SELECT ci.inbound_id, i.node_id
			FROM clients c
			INNER JOIN client_inbounds ci ON ci.client_id = c.id
			LEFT JOIN inbounds i ON i.id = ci.inbound_id
			WHERE c.email = ?
			ORDER BY ci.inbound_id`
	}
	rows, err := tx.QueryContext(ctx, query, email)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var refs []ClientInboundRef
	for rows.Next() {
		var ref ClientInboundRef
		if hasNodeID {
			var nodeID sql.NullInt64
			if err := rows.Scan(&ref.InboundID, &nodeID); err != nil {
				return nil, err
			}
			if nodeID.Valid && nodeID.Int64 > 0 {
				ref.NodeID = nullablePtr(nodeID)
			}
		} else {
			if err := rows.Scan(&ref.InboundID); err != nil {
				return nil, err
			}
		}
		refs = append(refs, ref)
	}
	return refs, rows.Err()
}

// ListAllClientInboundRefs loads inbound and node memberships for every client
// traffic row in one query, keyed by traffic_id.
func (tx *Tx) ListAllClientInboundRefs(ctx context.Context) (map[int64][]ClientInboundRef, error) {
	hasNodeID, err := tx.inboundHasNodeID(ctx)
	if err != nil {
		return nil, err
	}
	query := `
		SELECT ct.id, ci.inbound_id
		FROM client_traffics ct
		INNER JOIN clients c ON c.email = ct.email
		INNER JOIN client_inbounds ci ON ci.client_id = c.id
		ORDER BY ct.id, ci.inbound_id`
	if hasNodeID {
		query = `
			SELECT ct.id, ci.inbound_id, i.node_id
			FROM client_traffics ct
			INNER JOIN clients c ON c.email = ct.email
			INNER JOIN client_inbounds ci ON ci.client_id = c.id
			LEFT JOIN inbounds i ON i.id = ci.inbound_id
			ORDER BY ct.id, ci.inbound_id`
	}
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	byTraffic := make(map[int64][]ClientInboundRef)
	for rows.Next() {
		var trafficID int64
		var ref ClientInboundRef
		if hasNodeID {
			var nodeID sql.NullInt64
			if err := rows.Scan(&trafficID, &ref.InboundID, &nodeID); err != nil {
				return nil, err
			}
			if nodeID.Valid && nodeID.Int64 > 0 {
				ref.NodeID = nullablePtr(nodeID)
			}
		} else {
			if err := rows.Scan(&trafficID, &ref.InboundID); err != nil {
				return nil, err
			}
		}
		byTraffic[trafficID] = append(byTraffic[trafficID], ref)
	}
	return byTraffic, rows.Err()
}

func (tx *Tx) ListNodeClientTraffics(ctx context.Context, email string) (map[int64]NodeClientTraffic, error) {
	hasTable, err := tx.hasNodeTrafficTable(ctx)
	if err != nil {
		return nil, err
	}
	if !hasTable {
		return map[int64]NodeClientTraffic{}, nil
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT node_id, up, down
		FROM node_client_traffics
		WHERE email = ?
		ORDER BY node_id
	`, email)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[int64]NodeClientTraffic)
	for rows.Next() {
		var n NodeClientTraffic
		if err := rows.Scan(&n.NodeID, &n.Up, &n.Down); err != nil {
			return nil, err
		}
		out[n.NodeID] = n
	}
	return out, rows.Err()
}

func (tx *Tx) ListRuleClientNodes(ctx context.Context, ruleID, trafficID int64) (map[int64]RuleClientNode, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT rule_id, traffic_id, node_id, last_up, last_down, rem_up, rem_down, updated_at
		FROM xui_factor_rule_client_nodes
		WHERE rule_id = ? AND traffic_id = ?
		ORDER BY node_id
	`, ruleID, trafficID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[int64]RuleClientNode)
	for rows.Next() {
		n, err := scanRuleClientNode(rows)
		if err != nil {
			return nil, err
		}
		out[n.NodeID] = n
	}
	return out, rows.Err()
}

func (tx *Tx) ListAllRuleClientNodes(ctx context.Context) (map[RuleClientNodeKey]RuleClientNode, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT rule_id, traffic_id, node_id, last_up, last_down, rem_up, rem_down, updated_at
		FROM xui_factor_rule_client_nodes
		ORDER BY rule_id, traffic_id, node_id
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[RuleClientNodeKey]RuleClientNode)
	for rows.Next() {
		n, err := scanRuleClientNode(rows)
		if err != nil {
			return nil, err
		}
		out[RuleClientNodeKey{RuleID: n.RuleID, TrafficID: n.TrafficID, NodeID: n.NodeID}] = n
	}
	return out, rows.Err()
}

type RuleClientNodeKey struct {
	RuleID    int64
	TrafficID int64
	NodeID    int64
}

func scanRuleClientNode(rows *sql.Rows) (RuleClientNode, error) {
	var n RuleClientNode
	err := rows.Scan(
		&n.RuleID,
		&n.TrafficID,
		&n.NodeID,
		&n.LastUp,
		&n.LastDown,
		&n.RemUp,
		&n.RemDown,
		&n.UpdatedAt,
	)
	return n, err
}

func (tx *Tx) SnapshotClientNodes(ctx context.Context, email string, now int64) ([]RuleClientNode, error) {
	live, err := tx.ListNodeClientTraffics(ctx, email)
	if err != nil {
		return nil, err
	}
	return snapshotNodesFromMap(live, now), nil
}

func snapshotNodesFromMap(live map[int64]NodeClientTraffic, now int64) []RuleClientNode {
	if len(live) == 0 {
		return nil
	}
	nodes := make([]RuleClientNode, 0, len(live))
	for _, n := range live {
		nodes = append(nodes, RuleClientNode{
			NodeID:    n.NodeID,
			LastUp:    n.Up,
			LastDown:  n.Down,
			UpdatedAt: now,
		})
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].NodeID < nodes[j].NodeID })
	return nodes
}

func (tx *Tx) UpsertRuleClientNode(ctx context.Context, node RuleClientNode) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO xui_factor_rule_client_nodes(
			rule_id, traffic_id, node_id, last_up, last_down, rem_up, rem_down, updated_at
		)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(rule_id, traffic_id, node_id) DO UPDATE SET
			last_up = excluded.last_up,
			last_down = excluded.last_down,
			rem_up = excluded.rem_up,
			rem_down = excluded.rem_down,
			updated_at = excluded.updated_at
	`, node.RuleID, node.TrafficID, node.NodeID, node.LastUp, node.LastDown, node.RemUp, node.RemDown, node.UpdatedAt)
	return err
}

func (tx *Tx) DeleteRuleClientNode(ctx context.Context, ruleID, trafficID, nodeID int64) error {
	_, err := tx.ExecContext(ctx, `
		DELETE FROM xui_factor_rule_client_nodes
		WHERE rule_id = ? AND traffic_id = ? AND node_id = ?
	`, ruleID, trafficID, nodeID)
	return err
}

func (tx *Tx) ReplaceRuleClientNodes(ctx context.Context, ruleID, trafficID int64, nodes []RuleClientNode) error {
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM xui_factor_rule_client_nodes
		WHERE rule_id = ? AND traffic_id = ?
	`, ruleID, trafficID); err != nil {
		return err
	}
	for _, node := range nodes {
		node.RuleID = ruleID
		node.TrafficID = trafficID
		if err := tx.UpsertRuleClientNode(ctx, node); err != nil {
			return err
		}
	}
	return nil
}

func (tx *Tx) CopyRuleClientNodes(ctx context.Context, fromRuleID, toRuleID, trafficID int64) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO xui_factor_rule_client_nodes(
			rule_id, traffic_id, node_id, last_up, last_down, rem_up, rem_down, updated_at
		)
		SELECT ?, traffic_id, node_id, last_up, last_down, rem_up, rem_down, updated_at
		FROM xui_factor_rule_client_nodes
		WHERE rule_id = ? AND traffic_id = ?
	`, toRuleID, fromRuleID, trafficID)
	return err
}

func sameNodeID(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// ConflictingRuleForScopeClient returns another rule in states that overlaps
// the same host scope (or globally targets trafficID). Inbound scopes on
// distinct nodes do not conflict with each other.
func (tx *Tx) ConflictingRuleForScopeClient(ctx context.Context, trafficID int64, inboundID *int64, nodeID *int64, exceptRuleID int64, states ...string) (*Rule, error) {
	if len(states) == 0 {
		return nil, nil
	}
	rules, err := tx.RulesForTrafficInStates(ctx, trafficID, states...)
	if err != nil {
		return nil, err
	}
	var nodeByInbound map[int64]*int64
	loadNode := func(ibID int64) (*int64, error) {
		if nodeByInbound == nil {
			refs, err := tx.ListAllClientInboundRefs(ctx)
			if err != nil {
				return nil, err
			}
			nodeByInbound = make(map[int64]*int64)
			for _, list := range refs {
				for _, ref := range list {
					nodeByInbound[ref.InboundID] = ref.NodeID
				}
			}
		}
		return nodeByInbound[ibID], nil
	}

	for i := range rules {
		candidate := rules[i]
		if candidate.ID == exceptRuleID {
			continue
		}
		// Determine the candidate's inbound restriction: global scopes and
		// single-user rules without an inbound_id overlap every host scope.
		var candidateInbound *int64
		if candidate.Scope != nil {
			candidateInbound = candidate.Scope.InboundID
		} else if candidate.InboundID > 0 {
			candidateInbound = &candidate.InboundID
		}
		if candidateInbound == nil || inboundID == nil {
			return &candidate, nil
		}
		if *candidateInbound == *inboundID {
			return &candidate, nil
		}
		otherNode, err := loadNode(*candidateInbound)
		if err != nil {
			return nil, err
		}
		if sameNodeID(otherNode, nodeID) {
			return &candidate, nil
		}
	}
	return nil, nil
}

// seedActiveRuleClientNodes seeds node baselines once when upgrading an
// existing installation so previously accrued node counters are not re-factored.
func (tx *Tx) seedActiveRuleClientNodes(ctx context.Context, now int64) error {
	_, done, err := tx.GetMetaInt64(ctx, "node_baselines_seeded")
	if err != nil {
		return err
	}
	if done {
		return nil
	}
	hasTable, err := tx.hasNodeTrafficTable(ctx)
	if err != nil {
		return err
	}
	if hasTable {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO xui_factor_rule_client_nodes(
				rule_id, traffic_id, node_id, last_up, last_down, rem_up, rem_down, updated_at
			)
			SELECT rc.rule_id, rc.traffic_id, nct.node_id, nct.up, nct.down, 0, 0, ?
			FROM xui_factor_rule_clients rc
			INNER JOIN xui_factor_rules r ON r.id = rc.rule_id
			INNER JOIN node_client_traffics nct ON nct.email = rc.email
			WHERE r.state = ?
				AND NOT EXISTS (
					SELECT 1
					FROM xui_factor_rule_client_nodes existing
					WHERE existing.rule_id = rc.rule_id
						AND existing.traffic_id = rc.traffic_id
						AND existing.node_id = nct.node_id
				)
		`, now, StateActive); err != nil {
			return err
		}
	}
	return tx.SetMetaInt64(ctx, "node_baselines_seeded", now)
}
