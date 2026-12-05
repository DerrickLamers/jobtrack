// Package graph talks to Microsoft Graph using the OAuth 2.0 device code flow
// (delegated Mail.Read permission). The refresh token is kept in Postgres so the
// service stays signed in across restarts.
package graph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	scopes          = "https://graph.microsoft.com/Mail.Read offline_access"
	refreshTokenKey = "graph_refresh_token"
)

var ErrNeedsLogin = errors.New("not signed in to Microsoft 365: open the dashboard and complete device sign-in")

type StateStore interface {
	GetState(ctx context.Context, key string) (string, error)
	SetState(ctx context.Context, key, value string) error
	DeleteState(ctx context.Context, key string) error
}

type DeviceCode struct {
	UserCode        string
	VerificationURI string
	ExpiresAt       time.Time
}

type Auth struct {
	tenant   string
	clientID string
	store    StateStore
	http     *http.Client
	log      *slog.Logger

	mu          sync.Mutex
	accessToken string
	expiry      time.Time
	pending     *DeviceCode
	lastErr     string
	onSignedIn  func()
}

func NewAuth(tenant, clientID string, store StateStore, log *slog.Logger) *Auth {
	return &Auth{
		tenant:   tenant,
		clientID: clientID,
		store:    store,
		http:     &http.Client{Timeout: 30 * time.Second},
		log:      log,
	}
}

// OnSignedIn registers a callback run after a successful device sign-in.
func (a *Auth) OnSignedIn(fn func()) { a.onSignedIn = fn }

func (a *Auth) endpoint(path string) string {
	return "https://login.microsoftonline.com/" + url.PathEscape(a.tenant) + "/oauth2/v2.0/" + path
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Error        string `json:"error"`
	ErrorDesc    string `json:"error_description"`
}

func (a *Auth) postForm(ctx context.Context, endpoint string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := a.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(resp.Body).Decode(out)
}

// SignedIn reports whether a refresh token is stored.
func (a *Auth) SignedIn(ctx context.Context) bool {
	rt, err := a.store.GetState(ctx, refreshTokenKey)
	return err == nil && rt != ""
}

// Token returns a valid access token, refreshing it if needed.
func (a *Auth) Token(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.accessToken != "" && time.Until(a.expiry) > 2*time.Minute {
		return a.accessToken, nil
	}
	rt, err := a.store.GetState(ctx, refreshTokenKey)
	if err != nil {
		return "", err
	}
	if rt == "" {
		return "", ErrNeedsLogin
	}
	var tr tokenResponse
	err = a.postForm(ctx, a.endpoint("token"), url.Values{
		"client_id":     {a.clientID},
		"grant_type":    {"refresh_token"},
		"refresh_token": {rt},
		"scope":         {scopes},
	}, &tr)
	if err != nil {
		return "", fmt.Errorf("refresh token: %w", err)
	}
	if tr.Error != "" {
		if tr.Error == "invalid_grant" || tr.Error == "interaction_required" {
			_ = a.store.DeleteState(ctx, refreshTokenKey)
			a.lastErr = "Microsoft sign-in expired or was revoked; please sign in again."
			return "", ErrNeedsLogin
		}
		return "", fmt.Errorf("refresh token: %s: %s", tr.Error, firstLine(tr.ErrorDesc))
	}
	if err := a.saveTokens(ctx, &tr); err != nil {
		return "", err
	}
	return a.accessToken, nil
}

// caller holds a.mu
func (a *Auth) saveTokens(ctx context.Context, tr *tokenResponse) error {
	a.accessToken = tr.AccessToken
	a.expiry = time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second)
	if tr.RefreshToken != "" {
		if err := a.store.SetState(ctx, refreshTokenKey, tr.RefreshToken); err != nil {
			return fmt.Errorf("save refresh token: %w", err)
		}
	}
	return nil
}

// Pending returns the in-progress device code, if any, and the last auth error.
func (a *Auth) Pending() (*DeviceCode, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pending != nil && time.Now().After(a.pending.ExpiresAt) {
		a.pending = nil
	}
	return a.pending, a.lastErr
}

// StartDeviceLogin begins (or returns the existing) device code sign-in. Completion is
// polled in the background.
func (a *Auth) StartDeviceLogin(ctx context.Context) (*DeviceCode, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pending != nil && time.Until(a.pending.ExpiresAt) > 30*time.Second {
		return a.pending, nil
	}
	var dc struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		ExpiresIn       int    `json:"expires_in"`
		Interval        int    `json:"interval"`
		Error           string `json:"error"`
		ErrorDesc       string `json:"error_description"`
	}
	err := a.postForm(ctx, a.endpoint("devicecode"), url.Values{
		"client_id": {a.clientID},
		"scope":     {scopes},
	}, &dc)
	if err != nil {
		return nil, err
	}
	if dc.Error != "" {
		return nil, fmt.Errorf("%s: %s", dc.Error, firstLine(dc.ErrorDesc))
	}
	a.pending = &DeviceCode{
		UserCode:        dc.UserCode,
		VerificationURI: dc.VerificationURI,
		ExpiresAt:       time.Now().Add(time.Duration(dc.ExpiresIn) * time.Second),
	}
	a.lastErr = ""
	a.log.Info("device sign-in started", "url", dc.VerificationURI, "code", dc.UserCode)
	interval := time.Duration(max(dc.Interval, 5)) * time.Second
	go a.pollDeviceCode(dc.DeviceCode, interval, a.pending)
	return a.pending, nil
}

func (a *Auth) pollDeviceCode(deviceCode string, interval time.Duration, pending *DeviceCode) {
	ctx, cancel := context.WithDeadline(context.Background(), pending.ExpiresAt)
	defer cancel()
	fail := func(msg string) {
		a.mu.Lock()
		if a.pending == pending {
			a.pending = nil
		}
		a.lastErr = msg
		a.mu.Unlock()
		a.log.Warn("device sign-in failed", "error", msg)
	}
	for {
		select {
		case <-ctx.Done():
			fail("Sign-in code expired before it was used.")
			return
		case <-time.After(interval):
		}
		var tr tokenResponse
		err := a.postForm(ctx, a.endpoint("token"), url.Values{
			"client_id":   {a.clientID},
			"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
			"device_code": {deviceCode},
		}, &tr)
		if err != nil {
			a.log.Warn("device code poll", "error", err)
			continue
		}
		switch tr.Error {
		case "":
			a.mu.Lock()
			err := a.saveTokens(ctx, &tr)
			if a.pending == pending {
				a.pending = nil
			}
			if err != nil {
				a.lastErr = err.Error()
			}
			cb := a.onSignedIn
			a.mu.Unlock()
			if err == nil {
				a.log.Info("signed in to Microsoft 365")
				if cb != nil {
					go cb()
				}
			}
			return
		case "authorization_pending":
		case "slow_down":
			interval += 5 * time.Second
		default:
			fail(fmt.Sprintf("%s: %s", tr.Error, firstLine(tr.ErrorDesc)))
			return
		}
	}
}

// SignOut forgets the stored tokens.
func (a *Auth) SignOut(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.accessToken = ""
	a.expiry = time.Time{}
	return a.store.DeleteState(ctx, refreshTokenKey)
}

func firstLine(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		return s[:i]
	}
	return s
}
