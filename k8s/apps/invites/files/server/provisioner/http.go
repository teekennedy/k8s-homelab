package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"git.msng.to/teekennedy/k8s-homelab/invites/api"
	"git.msng.to/teekennedy/k8s-homelab/invites/invite"
)

const maxRequest = 64 << 10

// Handler serves the provisioner's API. Each request gets up to timeout, even
// if the client disconnects, so that closing a tab doesn't interrupt one.
func (s *Service) Handler(timeout time.Duration) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("GET /v1/config", func(w http.ResponseWriter, r *http.Request) {
		config, err := s.Config(r.Context())
		respond(w, r, config, err)
	})
	mux.HandleFunc("POST /v1/verify", handle(timeout, func(ctx context.Context, signed invite.Signed) (struct{}, error) {
		return struct{}{}, s.Verify(ctx, signed)
	}))
	mux.HandleFunc("POST /v1/revoke", handle(timeout, func(ctx context.Context, signed invite.Signed) (api.RevokeResponse, error) {
		status, err := s.Revoke(ctx, signed)
		return api.RevokeResponse{Status: status}, err
	}))
	mux.HandleFunc("POST /v1/redeem", handle(timeout, s.Redeem))
	mux.HandleFunc("POST /v1/accounts", handle(timeout, s.Accounts))
	return mux
}

func handle[In, Out any](timeout time.Duration, f func(context.Context, In) (Out, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in In
		if err := decode(http.MaxBytesReader(w, r.Body, maxRequest), &in); err != nil {
			respond(w, r, nil, &api.Error{Code: api.CodeInvalidInvite, Message: "The request isn't valid."})
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), timeout)
		defer cancel()
		out, err := f(ctx, in)
		respond(w, r, out, err)
	}
}

func decode(body io.Reader, out any) error {
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err //nolint:wrapcheck // Only checked for nil.
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after the request")
	}
	return nil
}

func respond(w http.ResponseWriter, r *http.Request, body any, err error) {
	status := http.StatusOK
	if err != nil {
		var apiErr *api.Error
		if !errors.As(err, &apiErr) {
			// The details stay in the log.
			slog.ErrorContext(r.Context(), "request failed", "path", r.URL.Path, "error", err)
			apiErr = &api.Error{
				Code:    api.CodeUnavailable,
				Message: "This is taking longer than expected. Wait a minute, then try again with the same details.",
			}
		}
		status, body = statusFor(apiErr.Code), apiErr
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.WarnContext(r.Context(), "writing response", "error", err)
	}
}

func statusFor(code string) int {
	switch code {
	case api.CodeUnavailable:
		return http.StatusServiceUnavailable
	case api.CodeRateLimited:
		return http.StatusTooManyRequests
	case api.CodeInProgress, api.CodeRedeemed:
		return http.StatusConflict
	case api.CodeExpired, api.CodeRevoked:
		return http.StatusGone
	default:
		return http.StatusUnprocessableEntity
	}
}
