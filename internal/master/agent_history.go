package master

import (
	"encoding/json"

	"x-watch/internal/common"
)

// QueryAgentSamples 查询节点资源历史。
// from/to 为 unix 毫秒，to=0 表示不设上界。
// limit>0 时在 SQL 层按行号等距抽样到最多 limit 个点（始终保留首尾），
// 这样「全部（保留期）」即使保留 180 天也能覆盖完整区间，而不是只返回最近 N 条。
func (s *Store) QueryAgentSamples(agentID string, from, to int64, limit int) ([]common.AgentSample, error) {
	if agentID == "" {
		return []common.AgentSample{}, nil
	}
	where := `agent_id = ? AND ts >= ? AND (? = 0 OR ts <= ?)`
	args := []any{agentID, from, to, to}
	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent_samples WHERE `+where, args...).Scan(&total); err != nil {
		return nil, err
	}
	if total == 0 {
		return []common.AgentSample{}, nil
	}
	stride := 1
	if limit == 1 {
		return s.readAgentSampleRows(agentID,
			`SELECT ts, data FROM agent_samples WHERE `+where+` ORDER BY ts DESC LIMIT 1`, args)
	}
	if limit > 1 && total > limit {
		// 预留 1 个名额给最新点（rn=total），其余按 ceil((total-1)/(limit-1)) 抽样。
		stride = (total - 1 + limit - 2) / (limit - 1)
		if stride < 1 {
			stride = 1
		}
	}
	query := `SELECT ts, data FROM agent_samples WHERE ` + where + ` ORDER BY ts`
	qargs := args
	if stride > 1 {
		// ROW_NUMBER 在过滤后的结果集上编号；rn % stride = 1 取等距点，rn = total 保住最新点。
		query = `SELECT ts, data FROM (
			SELECT ts, data, ROW_NUMBER() OVER (ORDER BY ts) AS rn
			FROM agent_samples WHERE ` + where + `
		) WHERE rn % ? = 1 OR rn = ? ORDER BY ts`
		qargs = append(append([]any{}, args...), stride, total)
	}
	return s.readAgentSampleRows(agentID, query, qargs...)
}

// readAgentSampleRows 执行查询并反序列化采样点。
func (s *Store) readAgentSampleRows(agentID, query string, args ...any) ([]common.AgentSample, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]common.AgentSample, 0, 256)
	for rows.Next() {
		var ts int64
		var data string
		if err := rows.Scan(&ts, &data); err != nil {
			continue
		}
		var sm common.AgentSample
		if err := json.Unmarshal([]byte(data), &sm); err != nil {
			continue
		}
		sm.AgentID = agentID
		sm.TS = ts
		out = append(out, sm)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
