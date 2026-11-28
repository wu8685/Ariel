package main

import (
	"context"
	"database/sql"
)

type restartChainState struct {
	ChainKey      string
	HopCount      int
	IdleHops      int
	Status        string
	LastMessageID string
}

func read0152RestartChains(ctx context.Context, db *sql.DB, groupID string) (map[string]restartChainState, error) {
	rows, err := db.QueryContext(ctx, `SELECT chain_key,hop_count,idle_hops,status,last_message_id FROM group_relay_chains WHERE group_id=?`, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	chains := map[string]restartChainState{}
	for rows.Next() {
		var chain restartChainState
		if err := rows.Scan(&chain.ChainKey, &chain.HopCount, &chain.IdleHops, &chain.Status, &chain.LastMessageID); err != nil {
			return nil, err
		}
		chains[chain.ChainKey] = chain
	}
	return chains, rows.Err()
}

func check0152RestartChains(phase string, before, after map[string]restartChainState, readErr error) []Check {
	valid := readErr == nil && len(before) > 0 && len(before) == len(after)
	keys, hops, idle, statuses, messages := valid, valid, valid, valid, valid
	for key, expected := range before {
		actual, exists := after[key]
		keys = keys && exists && actual.ChainKey == expected.ChainKey
		hops = hops && exists && actual.HopCount == expected.HopCount
		idle = idle && exists && actual.IdleHops == expected.IdleHops
		statuses = statuses && exists && actual.Status == expected.Status
		messages = messages && exists && actual.LastMessageID == expected.LastMessageID
	}
	return []Check{
		{Name: phase + "-chain-count", Pass: valid},
		{Name: phase + "-chain-key", Pass: keys},
		{Name: phase + "-hop-count", Pass: hops},
		{Name: phase + "-idle-hops", Pass: idle},
		{Name: phase + "-status", Pass: statuses},
		{Name: phase + "-last-message-id", Pass: messages},
	}
}
