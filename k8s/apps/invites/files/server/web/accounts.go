package web

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"git.msng.to/teekennedy/k8s-homelab/invites/api"
)

const (
	// accountsPerRequest keeps requests within the provisioner's size limit.
	accountsPerRequest = 500
	// refreshTimeout limits how long a page waits for the provisioner.
	refreshTimeout = 5 * time.Second
)

// accounts returns the accounts that invites have created, by token hash. The
// provisioner can finish one after its request has failed, so this also
// records any that are new.
func (s *Server) accounts(ctx context.Context, records ...Record) (map[string]api.Account, error) {
	accounts := map[string]api.Account{}
	for chunk := range slices.Chunk(records, accountsPerRequest) {
		tokens := make([]string, 0, len(chunk))
		for _, r := range chunk {
			tokens = append(tokens, r.Token)
		}
		found, err := s.Provisioner.Accounts(ctx, tokens)
		if err != nil {
			return nil, fmt.Errorf("finding accounts: %w", err)
		}
		for _, r := range chunk {
			account, ok := found[r.Payload.TokenHash]
			if !ok {
				continue
			}
			accounts[r.Payload.TokenHash] = account
			if r.Username != "" {
				continue
			}
			if err := s.Store.SetUsername(ctx, r.Key, account.Username); err != nil {
				slog.ErrorContext(ctx, "recording that an invite was used", "error", err)
			}
		}
	}
	return accounts, nil
}

// refresh marks records whose invites have been used. If the provisioner isn't
// available, it leaves them as they were saved.
func (s *Server) refresh(ctx context.Context, records []Record) {
	ctx, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	unused := slices.DeleteFunc(slices.Clone(records), func(r Record) bool { return r.Username != "" })
	accounts, err := s.accounts(ctx, unused...)
	if err != nil {
		slog.ErrorContext(ctx, "refreshing invites", "error", err)
		return
	}
	for i := range records {
		if account, ok := accounts[records[i].Payload.TokenHash]; ok {
			records[i].Username = account.Username
		}
	}
}
