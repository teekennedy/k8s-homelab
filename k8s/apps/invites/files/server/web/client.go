package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"git.msng.to/teekennedy/k8s-homelab/invites/api"
	"git.msng.to/teekennedy/k8s-homelab/invites/invite"
)

const maxProvisionerResponse = 1 << 20

// Client calls the provisioner. When the provisioner refuses a request, its
// methods return an *api.Error.
type Client struct {
	url    string
	client *http.Client
}

// NewClient returns a client. The timeout should be longer than the
// provisioner's own.
func NewClient(url string, timeout time.Duration) *Client {
	return &Client{url: strings.TrimSuffix(url, "/"), client: &http.Client{Timeout: timeout}}
}

// Config returns what invites can contain.
func (c *Client) Config(ctx context.Context) (config api.Config, err error) {
	return config, c.call(ctx, http.MethodGet, "/v1/config", nil, &config)
}

// Verify checks that an invite could be redeemed now.
func (c *Client) Verify(ctx context.Context, signed invite.Signed) error {
	return c.call(ctx, http.MethodPost, "/v1/verify", signed, &struct{}{})
}

// Revoke makes sure that an invite can't be used, and says why it can't.
func (c *Client) Revoke(ctx context.Context, signed invite.Signed) (api.RevokeStatus, error) {
	var out api.RevokeResponse
	err := c.call(ctx, http.MethodPost, "/v1/revoke", signed, &out)
	if err == nil && out.Status == "" {
		return "", errors.New("the provisioner returned no status")
	}
	return out.Status, err
}

// Redeem creates a user from an invite.
func (c *Client) Redeem(ctx context.Context, req api.RedeemRequest) (out api.RedeemResponse, err error) {
	return out, c.call(ctx, http.MethodPost, "/v1/redeem", req, &out)
}

// Accounts returns the accounts that invites have created, by token hash.
func (c *Client) Accounts(ctx context.Context, tokens []string) (map[string]api.Account, error) {
	var out api.AccountsResponse
	err := c.call(ctx, http.MethodPost, "/v1/accounts", api.AccountsRequest{Tokens: tokens}, &out)
	return out.Accounts, err
}

func (c *Client) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader = http.NoBody
	if in != nil {
		encoded, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("encoding provisioner request: %w", err)
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.url+path, body)
	if err != nil {
		return fmt.Errorf("creating provisioner request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("calling the provisioner: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxProvisionerResponse))
	if resp.StatusCode != http.StatusOK {
		var apiErr api.Error
		if err := dec.Decode(&apiErr); err != nil || apiErr.Code == "" {
			return fmt.Errorf("the provisioner returned %s", resp.Status)
		}
		return &apiErr
	}
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("decoding provisioner response: %w", err)
	}
	return nil
}
