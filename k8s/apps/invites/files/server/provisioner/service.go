// Package provisioner turns signed invites into LLDAP users. It holds the
// LLDAP admin password, so it checks everything it is sent, and the only
// change it can make is to create a user from a valid invite.
package provisioner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"git.msng.to/teekennedy/k8s-homelab/invites/api"
	"git.msng.to/teekennedy/k8s-homelab/invites/invite"
	"git.msng.to/teekennedy/k8s-homelab/invites/ratelimit"
)

const saveAttempts = 5

var (
	// errNotOurs means LLDAP has a different user with the saved username.
	errNotOurs = errors.New("LLDAP has a different user with this username")
	// errUnclear means the user in LLDAP has changed, but may be ours.
	errUnclear = errors.New("LLDAP has a user with this username who may be this invite's, so an admin needs to check them")
	// errNotCreated means LLDAP refused to create the user, and a successful
	// lookup afterwards confirmed that they don't exist.
	errNotCreated = errors.New("LLDAP refused to create the user")
)

// Directory is LLDAP.
type Directory interface {
	Groups(ctx context.Context) (map[string]int, error)
	Users(ctx context.Context) ([]DirectoryUser, error)
	CreateUser(ctx context.Context, user User) error
	AddToGroup(ctx context.Context, userID string, groupID int) error
}

// Cluster stores the state and watches bootstrap Jobs.
type Cluster interface {
	Load(ctx context.Context) (*State, error)
	// Save returns ErrConflict if the stored state has changed.
	Save(ctx context.Context, s *State) error
	BootstrapActive(ctx context.Context) (bool, error)
}

// Options configure a Service.
type Options struct {
	Verifier *invite.Verifier
	Signers  []invite.Signer
	// Allowed are the only groups that invites can grant.
	Allowed []invite.Group
	// Reserved returns usernames that invitees can't have.
	Reserved  func() ([]string, error)
	Directory Directory
	Cluster   Cluster
	Now       func() time.Time
	// BootstrapWait is how long to wait for bootstrap Jobs to finish, checking
	// every BootstrapPoll.
	BootstrapWait time.Duration
	BootstrapPoll time.Duration
}

// Service checks, revokes and redeems invites.
type Service struct {
	Options
	limiter *ratelimit.Limiter
	// mu allows one redemption at a time.
	mu sync.Mutex
}

// New returns a Service. It fails if the allowlist could grant admin access.
func New(o Options) (*Service, error) {
	if err := invite.CheckAllowlist(o.Allowed); err != nil {
		return nil, fmt.Errorf("checking allowed groups: %w", err)
	}
	return &Service{Options: o, limiter: ratelimit.New(time.Minute, 10, 1000, o.Now)}, nil
}

// Config returns what invites can contain.
func (s *Service) Config(ctx context.Context) (api.Config, error) {
	existing, err := s.Directory.Groups(ctx)
	if err != nil {
		return api.Config{}, fmt.Errorf("listing groups: %w", err)
	}
	missing := func(name string) bool {
		_, ok := existing[name]
		return !ok
	}
	config := api.Config{
		Groups:             []invite.Group{},
		Signers:            []api.Signer{},
		MaxLifetimeSeconds: int64(invite.MaxLifetime.Seconds()),
	}
	for _, g := range s.Allowed {
		if !missing(g.Name) && !slices.ContainsFunc(g.Requires, missing) {
			config.Groups = append(config.Groups, g)
		}
	}
	for _, signer := range s.Signers {
		config.Signers = append(config.Signers, api.Signer{Name: signer.Name, CredentialID: signer.CredentialID})
	}
	return config, nil
}

// Verify checks that an invite could be redeemed now.
func (s *Service) Verify(ctx context.Context, signed invite.Signed) error {
	p, _, err := s.verify(signed)
	if err != nil {
		return err
	}
	state, err := s.Cluster.Load(ctx)
	if err != nil {
		return fmt.Errorf("loading state: %w", err)
	}
	if r := state.Redemption(p.TokenHash); r != nil {
		if r.Status == Pending {
			return inProgress()
		}
		return redeemed()
	}
	return s.checkRedeemable(state, p)
}

// Revoke makes sure that an invite can't be used, and says why it can't.
func (s *Service) Revoke(ctx context.Context, signed invite.Signed) (api.RevokeStatus, error) {
	p, _, err := s.Verifier.Verify(signed)
	if errors.Is(err, invite.ErrUnknownSigner) {
		return api.SignerRemoved, nil
	}
	if err != nil {
		return "", invalidInvite(err)
	}
	if p.Expired(s.Now()) {
		return api.Expired, nil
	}
	status := api.Revoked
	err = s.update(ctx, func(state *State) error {
		status = api.Revoked
		if r := state.Redemption(p.TokenHash); r != nil {
			status = api.Redeemed
			if r.Status == Complete {
				return nil
			}
			// A pending redemption can still be undone, so revoke it too. That
			// doesn't stop it from finishing.
		}
		state.Revoke(p.ID, time.Unix(p.ExpiresAt, 0), s.Now())
		return nil
	})
	return status, err
}

// Redeem creates a user from an invite. Repeating a request is safe.
func (s *Service) Redeem(ctx context.Context, req api.RedeemRequest) (api.RedeemResponse, error) {
	p, signer, err := s.verify(req.Invite)
	if err != nil {
		return api.RedeemResponse{}, err
	}
	// Nothing about existing users is revealed before this.
	if !p.MatchesToken(req.Token) {
		return api.RedeemResponse{}, invalidInvite(errors.New("wrong token"))
	}
	if !s.limiter.Allow(p.ID) {
		return api.RedeemResponse{}, &api.Error{
			Code: api.CodeRateLimited, Message: "Too many attempts. Wait a minute, then try again.",
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	user, r, err := s.reserve(ctx, p, signer, req.Profile)
	if err != nil {
		return api.RedeemResponse{}, err
	}
	if r.Status != Complete {
		if err := s.provision(ctx, r, user); err != nil {
			return api.RedeemResponse{}, err
		}
	}
	return api.RedeemResponse{
		Profile: invite.Profile{Username: user.ID, Email: user.Email, DisplayName: user.DisplayName},
		Groups:  user.Groups,
	}, nil
}

// Accounts returns the accounts that invites have created, including any that
// Reconcile finished. It leaves out accounts that aren't ready.
func (s *Service) Accounts(ctx context.Context, req api.AccountsRequest) (api.AccountsResponse, error) {
	state, err := s.Cluster.Load(ctx)
	if err != nil {
		return api.AccountsResponse{}, fmt.Errorf("loading state: %w", err)
	}
	accounts := map[string]api.Account{}
	for _, token := range req.Tokens {
		hash, err := invite.HashToken(token)
		if err != nil {
			continue
		}
		r := state.Redemption(hash)
		if r == nil || r.Status != Complete {
			continue
		}
		user, err := state.FindUser(r.Username)
		if err != nil {
			return api.AccountsResponse{}, err
		}
		account := api.Account{Username: r.Username, Removed: user == nil}
		if user != nil {
			account.Groups = user.Groups
		}
		accounts[hash] = account
	}
	return api.AccountsResponse{Accounts: accounts}, nil
}

// Reconcile finishes redemptions that were interrupted.
func (s *Service) Reconcile(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := s.Cluster.Load(ctx)
	if err != nil {
		return fmt.Errorf("loading state: %w", err)
	}
	var errs []error
	for _, r := range state.Ledger.Redemptions {
		if r.Status != Pending {
			continue
		}
		user, err := state.FindUser(r.Username)
		if err == nil && user == nil {
			err = errors.New("the saved user is missing from users.json")
		}
		if err == nil {
			err = s.provision(ctx, r, *user)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("finishing redemption of invite %s: %w", r.InviteID, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Service) verify(signed invite.Signed) (payload invite.Payload, signer string, err error) {
	payload, signer, err = s.Verifier.Verify(signed)
	if errors.Is(err, invite.ErrUnknownSigner) {
		return payload, "", &api.Error{Code: api.CodeUnknownSigner, Message: "This key isn't allowed to sign invites."}
	}
	if err != nil {
		return payload, "", invalidInvite(err)
	}
	return payload, signer, nil
}

func (s *Service) checkRedeemable(state *State, p invite.Payload) error {
	if p.Expired(s.Now()) {
		return &api.Error{Code: api.CodeExpired, Message: "This invite has expired."}
	}
	if state.IsRevoked(p.ID) {
		return &api.Error{Code: api.CodeRevoked, Message: "This invite was revoked."}
	}
	if err := invite.CheckGroups(p.Groups, s.Allowed); err != nil {
		return &api.Error{Code: api.CodeInvalidInvite, Message: err.Error()}
	}
	return nil
}

// reserve saves the new user and a pending redemption, or finds the ones saved
// by an earlier attempt.
func (s *Service) reserve(
	ctx context.Context, p invite.Payload, signer string, profile invite.Profile,
) (user User, r Redemption, err error) {
	err = s.update(ctx, func(state *State) error {
		if saved := state.Redemption(p.TokenHash); saved != nil {
			r = *saved
			user, err = resume(state, r, p, profile)
			return err
		}
		if err := s.checkRedeemable(state, p); err != nil {
			return err
		}
		user, err = s.newUser(ctx, state, p, profile)
		if err != nil {
			return err
		}
		r = Redemption{
			TokenHash: p.TokenHash, InviteID: p.ID, Username: user.ID,
			Signer: signer, Time: s.Now().UTC(), Status: Pending,
		}
		state.Ledger.Redemptions = append(state.Ledger.Redemptions, r)
		return state.AddUser(user)
	})
	return user, r, err
}

// resume returns the saved user if this is a repeat of the same request.
func resume(state *State, r Redemption, p invite.Payload, profile invite.Profile) (User, error) {
	saved, err := state.FindUser(r.Username)
	if err != nil {
		return User{}, err
	}
	// Its username may have been reserved since it was saved.
	profile, profileErr := profile.Normalize(nil)
	same := saved != nil && profileErr == nil && r.InviteID == p.ID &&
		profile == invite.Profile{Username: saved.ID, Email: saved.Email, DisplayName: saved.DisplayName}
	switch {
	case same:
		return *saved, nil
	case r.Status == Complete:
		return User{}, redeemed()
	default:
		return User{}, inProgress()
	}
}

func (s *Service) newUser(
	ctx context.Context, state *State, p invite.Payload, profile invite.Profile,
) (User, error) {
	reserved, err := s.Reserved()
	if err != nil {
		return User{}, fmt.Errorf("loading reserved usernames: %w", err)
	}
	profile, err = profile.Normalize(reserved)
	if err != nil {
		return User{}, fieldError(err)
	}
	saved, err := state.FindUser(profile.Username)
	if err != nil {
		return User{}, err
	}
	if saved != nil || state.UsernameUsed(profile.Username) {
		return User{}, fieldError(invite.UsernameTaken())
	}
	existing, err := s.Directory.Users(ctx)
	if err != nil {
		return User{}, fmt.Errorf("listing users: %w", err)
	}
	if find(existing, profile.Username) != nil {
		return User{}, fieldError(invite.UsernameTaken())
	}
	sameEmail := func(u DirectoryUser) bool { return strings.EqualFold(u.Email, profile.Email) }
	if slices.ContainsFunc(existing, sameEmail) || emailSaved(state, profile.Email) {
		return User{}, fieldError(&invite.FieldError{Field: "email", Message: "That email address is already in use."})
	}
	return User{
		ID: profile.Username, Email: profile.Email, DisplayName: profile.DisplayName, Groups: p.Groups,
	}, nil
}

// provision creates a saved user in LLDAP, then marks their redemption
// complete.
func (s *Service) provision(ctx context.Context, r Redemption, user User) error {
	// Someone may have edited the user by hand since they were saved.
	if err := invite.CheckGroups(user.Groups, s.Allowed); err != nil {
		return fmt.Errorf("checking the saved user: %w", err)
	}
	groupIDs, err := s.groupIDs(ctx, user.Groups)
	if err != nil {
		return err
	}
	// The user is saved, so any Job that starts after this will keep them.
	if err := s.waitForBootstrap(ctx); err != nil {
		return err
	}
	existing, err := s.ensureUser(ctx, r, user)
	if err != nil {
		return s.handleCreateError(ctx, r.TokenHash, err)
	}
	// Save this before anything else can fail, so that a retry recognizes the
	// account even if an admin has changed it.
	if err := s.updateRedemption(ctx, r.TokenHash, func(r *Redemption) { r.UserUUID = existing.UUID }); err != nil {
		return err
	}
	if err := s.addGroups(ctx, *existing, groupIDs); err != nil {
		return err
	}
	if err := s.checkCreated(ctx, *existing, user.Groups); err != nil {
		return err
	}
	return s.updateRedemption(ctx, r.TokenHash, func(r *Redemption) { r.Status = Complete })
}

func (s *Service) updateRedemption(ctx context.Context, tokenHash string, change func(*Redemption)) error {
	return s.update(ctx, func(state *State) error {
		r := state.Redemption(tokenHash)
		if r == nil {
			return errors.New("the redemption is missing from the ledger")
		}
		change(r)
		return nil
	})
}

func (s *Service) groupIDs(ctx context.Context, names []string) (map[string]int, error) {
	all, err := s.Directory.Groups(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing groups: %w", err)
	}
	ids := make(map[string]int, len(names))
	for _, name := range names {
		id, ok := all[name]
		if !ok {
			return nil, fmt.Errorf("group %q doesn't exist in LLDAP", name)
		}
		ids[name] = id
	}
	return ids, nil
}

func (s *Service) waitForBootstrap(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, s.BootstrapWait)
	defer cancel()
	for {
		active, err := s.Cluster.BootstrapActive(ctx)
		if err != nil {
			return fmt.Errorf("checking for bootstrap Jobs: %w", err)
		}
		if !active {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for a bootstrap Job: %w", ctx.Err())
		case <-time.After(s.BootstrapPoll):
		}
	}
}

// ensureUser returns the redemption's user in LLDAP, creating them if needed.
// It returns errNotOurs or errNotCreated only when the redemption should be
// undone, which is never after its account has been identified.
func (s *Service) ensureUser(ctx context.Context, r Redemption, user User) (*DirectoryUser, error) {
	existing, err := s.lookup(ctx, user.ID)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		createErr := s.Directory.CreateUser(ctx, user)
		if existing, err = s.lookup(ctx, user.ID); err != nil {
			return nil, errors.Join(createErr, err)
		}
		var rejected *RejectedError
		if existing == nil && r.UserUUID == "" && errors.As(createErr, &rejected) {
			return nil, fmt.Errorf("%w: %w", errNotCreated, createErr)
		}
		if existing == nil {
			return nil, fmt.Errorf("creating the user: %w", errors.Join(createErr, errors.New("user not found afterwards")))
		}
		// If creation failed but the user exists, bootstrap may have created
		// them. The check below decides.
	}
	return existing, checkOwner(r, user, *existing)
}

// checkOwner checks that an account in LLDAP is the redemption's. An admin can
// change an account before its redemption finishes, so a difference doesn't
// prove that it's someone else's:
//   - Undoing the redemption of our own account makes bootstrap delete it.
//   - Keeping the redemption for someone else's account makes bootstrap give
//     that account our email, which can reset its password. That can't happen
//     if the emails are the same.
func checkOwner(r Redemption, user User, got DirectoryUser) error {
	switch {
	case r.UserUUID != "" && got.UUID == r.UserUUID:
		return nil
	case matches(got, user) && subset(got.Groups, user.Groups):
		return nil // Bootstrap can create it, or delete it and create it again.
	case r.UserUUID == "" && !strings.EqualFold(got.Email, user.Email):
		return errNotOurs
	default:
		return errUnclear
	}
}

// handleCreateError removes the saved user when that's certain to be safe.
func (s *Service) handleCreateError(ctx context.Context, tokenHash string, err error) error {
	var result *api.Error
	switch {
	case errors.Is(err, errNotOurs):
		// Bootstrap would otherwise apply our saved email to the other user,
		// and whoever holds that email could then reset their password.
		result = fieldError(invite.UsernameTaken())
	case errors.Is(err, errNotCreated):
		result = &api.Error{
			Code:    api.CodeUnavailable,
			Message: "Your account couldn't be created. Check your details, then try again.",
		}
	default:
		return err
	}
	slog.ErrorContext(ctx, "undoing redemption", "error", err)
	if undoErr := s.update(ctx, func(state *State) error { state.Undo(tokenHash); return nil }); undoErr != nil {
		return fmt.Errorf("undoing redemption: %w", errors.Join(err, undoErr))
	}
	return result
}

func (s *Service) addGroups(ctx context.Context, user DirectoryUser, groupIDs map[string]int) error {
	for name, id := range groupIDs {
		if slices.Contains(user.Groups, name) {
			continue
		}
		err := s.Directory.AddToGroup(ctx, user.ID, id)
		// LLDAP also refuses if bootstrap just added the user. checkCreated
		// decides.
		var rejected *RejectedError
		if err != nil && !errors.As(err, &rejected) {
			return fmt.Errorf("adding the user to %s: %w", name, err)
		}
	}
	return nil
}

// checkCreated checks that the account still exists and has its groups.
func (s *Service) checkCreated(ctx context.Context, account DirectoryUser, groups []string) error {
	got, err := s.lookup(ctx, account.ID)
	if err != nil {
		return err
	}
	if got == nil || got.UUID != account.UUID || !subset(groups, got.Groups) {
		return errors.New("the user in LLDAP was replaced, or isn't in all of their groups")
	}
	return nil
}

func (s *Service) lookup(ctx context.Context, id string) (*DirectoryUser, error) {
	users, err := s.Directory.Users(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing users: %w", err)
	}
	return find(users, id), nil
}

// update loads, changes and saves the state. It starts over if the state
// changes in the meantime, so change can run more than once.
func (s *Service) update(ctx context.Context, change func(*State) error) error {
	for range saveAttempts {
		state, err := s.Cluster.Load(ctx)
		if err != nil {
			return fmt.Errorf("loading state: %w", err)
		}
		if err := change(state); err != nil {
			return err
		}
		err = s.Cluster.Save(ctx, state)
		if err == nil {
			return nil
		}
		if !errors.Is(err, ErrConflict) {
			return fmt.Errorf("saving state: %w", err)
		}
	}
	return fmt.Errorf("saving state: %w", ErrConflict)
}

func find(users []DirectoryUser, id string) *DirectoryUser {
	if i := slices.IndexFunc(users, func(u DirectoryUser) bool { return strings.EqualFold(u.ID, id) }); i >= 0 {
		return &users[i]
	}
	return nil
}

func emailSaved(state *State, email string) bool {
	for _, raw := range state.Users {
		if user, err := decodeUser(raw); err == nil && strings.EqualFold(user.Email, email) {
			return true
		}
	}
	return false
}

func matches(got DirectoryUser, want User) bool {
	return strings.EqualFold(got.Email, want.Email) && got.DisplayName == want.DisplayName
}

func subset(a, b []string) bool {
	return !slices.ContainsFunc(a, func(name string) bool { return !slices.Contains(b, name) })
}

func redeemed() *api.Error {
	return &api.Error{Code: api.CodeRedeemed, Message: "This invite has already been used."}
}

func inProgress() *api.Error {
	return &api.Error{
		Code:    api.CodeInProgress,
		Message: "This invite is already creating an account. To finish, enter the same details as before.",
	}
}

func invalidInvite(err error) *api.Error {
	slog.Warn("rejected invite", "error", err)
	return &api.Error{Code: api.CodeInvalidInvite, Message: "This invite isn't valid."}
}

func fieldError(err error) *api.Error {
	var field *invite.FieldError
	if errors.As(err, &field) {
		return &api.Error{Code: api.CodeInvalidField, Field: field.Field, Message: field.Message}
	}
	return &api.Error{Code: api.CodeUnavailable, Message: "Something went wrong. Try again."}
}
