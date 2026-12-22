package api

import (
	"context"
	"errors"

	"github.com/nvlannasik/nightjar/internal/agent/api/gen"
	"github.com/nvlannasik/nightjar/internal/agent/users"
)

const maxDisplayName = 128

// storeErr maps a users-store failure to the API's error; anything else is a 503.
func (s *Server) storeErr(ctx context.Context, what string, err error) error {
	switch {
	case errors.Is(err, users.ErrNotFound):
		return errUserNotFound
	case errors.Is(err, users.ErrUsernameTaken):
		return errUsernameTaken
	case errors.Is(err, users.ErrEmailTaken):
		return errEmailTaken
	case errors.Is(err, users.ErrLastAdmin):
		return errLastAdmin
	}
	return s.unavailable(ctx, what, err)
}

// ListUsers answers every account, oldest first.
func (s *Server) ListUsers(ctx context.Context, _ gen.ListUsersRequestObject) (gen.ListUsersResponseObject, error) {
	all, err := s.d.Users.List(ctx)
	if err != nil {
		return nil, s.storeErr(ctx, "list users", err)
	}
	items := make([]gen.User, 0, len(all))
	for _, u := range all {
		items = append(items, toUser(u))
	}
	return gen.ListUsers200JSONResponse{Items: items}, nil
}

// CreateUser makes an account, recording the caller as its creator.
func (s *Server) CreateUser(ctx context.Context, req gen.CreateUserRequestObject) (gen.CreateUserResponseObject, error) {
	b := req.Body
	if b == nil {
		return nil, errInvalidUsername
	}
	email := deref(b.Email)
	var emailErr error
	if email != "" {
		emailErr = users.ValidEmail(email)
	}
	for _, err := range []error{users.ValidUsername(b.Username), emailErr, users.ValidRole(string(b.Role)), users.ValidPassword(b.Password)} {
		if err != nil {
			return nil, validationErr(err)
		}
	}
	hash, err := s.d.Hash(b.Password)
	if err != nil {
		return nil, s.hashErr(ctx, err)
	}
	display := bound(deref(b.DisplayName), maxDisplayName)
	if display == "" {
		display = b.Username
	}
	by := userFromCtx(ctx).ID
	u, err := s.d.Users.Create(ctx, users.NewUser{Username: b.Username, Email: email, DisplayName: display,
		Role: string(b.Role), PasswordHash: hash, CreatedBy: &by})
	if err != nil {
		return nil, s.storeErr(ctx, "create user", err)
	}
	s.audit(ctx, "user created", by, u.ID, "role", u.Role)
	return gen.CreateUser201JSONResponse(toUser(u)), nil
}

// GetUser answers one account.
func (s *Server) GetUser(ctx context.Context, req gen.GetUserRequestObject) (gen.GetUserResponseObject, error) {
	u, found, err := s.d.Users.ByID(ctx, req.Id)
	if err != nil {
		return nil, s.storeErr(ctx, "get user", err)
	}
	if !found {
		return nil, errUserNotFound
	}
	return gen.GetUser200JSONResponse(toUser(u)), nil
}

// UpdateUser changes role, disabled, display name or email. Disabling ends the user's sessions; the last
// active admin cannot be demoted or disabled, not even by themselves.
func (s *Server) UpdateUser(ctx context.Context, req gen.UpdateUserRequestObject) (gen.UpdateUserResponseObject, error) {
	b := req.Body
	if b == nil {
		return nil, errInvalidRole
	}
	p := users.Patch{Email: b.Email, Disabled: b.Disabled}
	if b.Role != nil {
		if err := users.ValidRole(string(*b.Role)); err != nil {
			return nil, validationErr(err)
		}
		r := string(*b.Role)
		p.Role = &r
	}
	if b.Email != nil && *b.Email != "" {
		if err := users.ValidEmail(*b.Email); err != nil {
			return nil, validationErr(err)
		}
	}
	if b.DisplayName != nil {
		d := bound(*b.DisplayName, maxDisplayName)
		p.DisplayName = &d
	}
	u, err := s.d.Users.Update(ctx, req.Id, p)
	if err != nil {
		return nil, s.storeErr(ctx, "update user", err)
	}
	s.auditUpdate(ctx, b, u)
	if b.Disabled != nil && *b.Disabled {
		if err := s.d.Sessions.DeleteForUser(ctx, u.ID); err != nil {
			return nil, s.unavailable(ctx, "revoke sessions", err)
		}
	}
	return gen.UpdateUser200JSONResponse(toUser(u)), nil
}

// auditUpdate logs the role and access changes an update asked for; a name or email edit is not one.
func (s *Server) auditUpdate(ctx context.Context, b *gen.UpdateUserRequest, u users.User) {
	by := userFromCtx(ctx).ID
	if b.Role != nil {
		s.audit(ctx, "user role changed", by, u.ID, "role", u.Role)
	}
	if b.Disabled != nil {
		event := "user enabled"
		if u.Disabled {
			event = "user disabled"
		}
		s.audit(ctx, event, by, u.ID)
	}
}

// SetUserPassword replaces a password (no current one needed: the caller is an admin) and ends all the user's sessions.
func (s *Server) SetUserPassword(ctx context.Context, req gen.SetUserPasswordRequestObject) (gen.SetUserPasswordResponseObject, error) {
	if req.Body == nil {
		return nil, errWeakPassword
	}
	if err := users.ValidPassword(req.Body.Password); err != nil {
		return nil, validationErr(err)
	}
	if err := s.mustExist(ctx, req.Id); err != nil {
		return nil, err
	}
	hash, err := s.d.Hash(req.Body.Password)
	if err != nil {
		return nil, s.hashErr(ctx, err)
	}
	if err := s.d.Users.SetPasswordAndRevoke(ctx, req.Id, hash, ""); err != nil {
		return nil, s.storeErr(ctx, "set password", err)
	}
	s.audit(ctx, "user password set", userFromCtx(ctx).ID, req.Id)
	return gen.SetUserPassword204Response{}, nil
}

// RevokeUserSessions signs a user out everywhere.
func (s *Server) RevokeUserSessions(ctx context.Context, req gen.RevokeUserSessionsRequestObject) (gen.RevokeUserSessionsResponseObject, error) {
	if err := s.mustExist(ctx, req.Id); err != nil {
		return nil, err
	}
	if err := s.d.Sessions.DeleteForUser(ctx, req.Id); err != nil {
		return nil, s.unavailable(ctx, "revoke sessions", err)
	}
	s.audit(ctx, "user sessions revoked", userFromCtx(ctx).ID, req.Id)
	return gen.RevokeUserSessions204Response{}, nil
}

func (s *Server) mustExist(ctx context.Context, id int64) error {
	_, found, err := s.d.Users.ByID(ctx, id)
	if err != nil {
		return s.storeErr(ctx, "user lookup", err)
	}
	if !found {
		return errUserNotFound
	}
	return nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func userFromCtx(ctx context.Context) users.User {
	u, _ := userFrom(ctx)
	return u
}
