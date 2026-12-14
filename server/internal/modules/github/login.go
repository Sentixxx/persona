package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Signing in from the app with GitHub's device flow (docs/extensions/connectors.md "Login supports"): the hub asks GitHub for a code
// with the GitHub CLI's OAuth App (ghCLIClientID), the user enters it at github.com/login/device, and the token GitHub
// then grants is kept sealed in the hub (connectorwire.Secrets) and used before a computer's gh login. Nobody registers an
// OAuth App; GitHub's authorization page says "GitHub CLI".

// ghCLIClientID is the GitHub CLI's OAuth App: oauthClientID in cli/cli's internal/authflow/flow.go, which its source
// says is "safe to be embedded in version control". The device flow needs no client secret.
const ghCLIClientID = "178c6fc778ccc68e1d6a"

// deviceScopes are what the connector uses (source.go MissingScopes): repo covers reading private repositories'
// PRs, issues, comments, checks and CI logs, searching code and issues, commenting and reviewing, and notifications.
const deviceScopes = "repo"

// deviceLogin is what is kept in the hub's secrets for GitHub. Hubs before #1089 also kept the user's own OAuth
// App's client_id: it is no longer read and is dropped at the next save; a token granted to it still works.
type deviceLogin struct {
	Token string `json:"token,omitempty"`
	// Account is the account the inbox was last read as (account.go), kept with the sign-in so that a restart does
	// not forget it. It is not a secret; this is the one store the connector has.
	Account *accountRecord `json:"account,omitempty"`
	// InboxMessages preserves message identities across a restart, in the same store as the account.
	InboxMessages map[string]inboxMessageRecord `json:"inbox_messages,omitempty"`
}

// devicePending is a device code waiting for the user.
type devicePending struct {
	code, userCode, uri string
	interval            int
	expires             time.Time
}

// UseSecrets gives the connector the hub's store for its sign-in (the device flow's token).
func (c *Connector) UseSecrets(s connectorwire.Secrets) {
	c.mu.Lock()
	c.secrets = s
	c.mu.Unlock()
}

// Reload forgets the sign-in read from the secrets, to read it again: the hub gives the connector back after an
// extension's held its id (#2830), which may have signed in, out or again meanwhile under the same id.
func (c *Connector) Reload() {
	c.mu.Lock()
	c.dev, c.devLoaded = deviceLogin{}, false
	// The account kept there too (restore): whoever held the id may have saved over it, and the check below
	// writes it back when it is gone.
	c.acct.restored, c.acct.kept = false, accountRecord{}
	c.mu.Unlock()
	c.kickCheck()
}

// deviceState is what the secrets keep, read once (again after Reload).
func (c *Connector) deviceState(ctx context.Context) deviceLogin {
	c.mu.Lock()
	s, loaded, d := c.secrets, c.devLoaded, c.dev
	c.mu.Unlock()
	if loaded || s == nil {
		return d
	}
	raw, err := s.Load(ctx)
	if err != nil {
		c.mu.Lock()
		c.devUnreadable = true
		c.mu.Unlock()
		return d
	}
	_ = json.Unmarshal(raw, &d)
	c.mu.Lock()
	c.dev, c.devLoaded, c.devUnreadable = d, true, false
	c.mu.Unlock()
	return d
}

// saveDevice changes what the secrets keep (change runs under c.mu) and saves it, one save at a time so that the
// last change is the one kept.
func (c *Connector) saveDevice(ctx context.Context, change func(*deviceLogin)) error {
	c.saving.Lock()
	defer c.saving.Unlock()
	var s connectorwire.Secrets
	for try := 0; ; try++ {
		c.deviceState(ctx) // what is kept already, so that the save does not drop it
		c.mu.Lock()
		// A store that cannot be read has nothing this save could drop: a new sign-in writes over it, the way out
		// of a secret that no longer opens.
		if s = c.secrets; s == nil || c.devLoaded || c.devUnreadable {
			break
		}
		c.mu.Unlock() // Reload forgot it meanwhile: read again, or the save would drop what is kept there
		if try == 8 {
			return errors.New("the GitHub sign-in store keeps changing")
		}
	}
	change(&c.dev)
	c.devLoaded = true
	raw, _ := json.Marshal(c.dev)
	c.mu.Unlock()
	if s == nil {
		return errors.New("no secrets store")
	}
	return s.Save(ctx, raw)
}

func (p devicePending) prompt(l i18n.Lang, err string) connectorwire.Prompt {
	return connectorwire.Prompt{Step: "device", Kind: connectorwire.PromptDeviceCode, URL: p.uri, UserCode: p.userCode, Interval: p.interval, Error: err,
		Hint: i18n.T(l, "connector-github.device_hint")}
}

// chooseDevicePrompt answers a device step taken while another sign-in source is chosen.
func chooseDevicePrompt(l i18n.Lang) connectorwire.Prompt {
	return connectorwire.Prompt{Step: "device", Error: i18n.T(l, "connector-github.choose_device")}
}

// LoginStep signs in with the device flow: the code, then waiting for the user.
func (c *Connector) LoginStep(ctx context.Context, step string, _ map[string]string) (connectorwire.Prompt, error) {
	switch step {
	case "":
		return c.startDevice(ctx)
	case "device":
		return c.pollDevice(ctx)
	}
	return connectorwire.Prompt{}, fmt.Errorf("unknown step %q", step)
}

var errDeviceLoginStale = errors.New("device login superseded")

// fetchDeviceCode asks GitHub for a fresh device code without installing it yet.
func (c *Connector) fetchDeviceCode(ctx context.Context) (devicePending, error) {
	var r struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		ExpiresIn       int    `json:"expires_in"`
		Interval        int    `json:"interval"`
		Error           string `json:"error"`
	}
	if err := c.postForm(ctx, "/login/device/code", url.Values{"client_id": {ghCLIClientID}, "scope": {deviceScopes}}, &r); err != nil {
		return devicePending{}, err
	}
	if r.DeviceCode == "" {
		why := r.Error
		if why == "" {
			why = "no device code"
		}
		return devicePending{}, i18n.Err("connector-github.no_device_code", i18n.Args{"reason": i18n.Verbatim(why)})
	}
	return devicePending{code: r.DeviceCode, userCode: r.UserCode, uri: r.VerificationURI, interval: max(r.Interval, 5),
		expires: time.Now().Add(time.Duration(r.ExpiresIn) * time.Second)}, nil
}

// startDevice asks GitHub for a code for the user to enter.
func (c *Connector) startDevice(ctx context.Context) (connectorwire.Prompt, error) {
	c.mu.Lock()
	wasDevice := c.source == SourceDevice
	c.mu.Unlock()
	p, err := c.fetchDeviceCode(ctx)
	if err != nil {
		return connectorwire.Prompt{}, err
	}
	l := i18n.From(ctx)
	prompt := p.prompt(l, "")
	c.mu.Lock()
	if wasDevice && c.source != SourceDevice {
		c.mu.Unlock()
		return chooseDevicePrompt(l), nil
	}
	c.pending = &p
	c.mu.Unlock()
	return prompt, nil
}

// pendingPromptLocked reports whether p is still the active device login under c.mu, returning either its prompt or a
// non-completing prompt reflecting the current state.
func (c *Connector) pendingPromptLocked(l i18n.Lang, p *devicePending) (connectorwire.Prompt, bool) {
	if c.source != SourceDevice {
		return chooseDevicePrompt(l), false
	}
	if c.pending != p {
		if c.pending != nil {
			return c.pending.prompt(l, ""), false
		}
		return connectorwire.Prompt{Step: "device", Error: notSignedIn}, false
	}
	return p.prompt(l, ""), true
}

// pollDevice asks GitHub once whether the user has entered the code; the same step while not yet.
func (c *Connector) pollDevice(ctx context.Context) (connectorwire.Prompt, error) {
	l := i18n.From(ctx)
	c.mu.Lock()
	if c.source != SourceDevice {
		c.mu.Unlock()
		return chooseDevicePrompt(l), nil
	}
	p := c.pending
	c.mu.Unlock()
	if p == nil {
		return c.startDevice(ctx)
	}
	if time.Now().After(p.expires) {
		return c.restartPending(ctx, p, i18n.T(l, "connector-github.code_expired"))
	}
	var r struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		Interval    int    `json:"interval"`
	}
	err := c.postForm(ctx, "/login/oauth/access_token", url.Values{"client_id": {ghCLIClientID}, "device_code": {p.code},
		"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}}, &r)
	if err != nil {
		return connectorwire.Prompt{}, err
	}
	switch {
	case r.AccessToken != "":
	case r.Error == "authorization_pending" || r.Error == "slow_down":
		c.mu.Lock()
		if r.Error == "slow_down" && c.source == SourceDevice && c.pending == p {
			p.interval = max(r.Interval, p.interval+5)
		}
		prompt, _ := c.pendingPromptLocked(l, p)
		c.mu.Unlock()
		return prompt, nil
	case r.Error == "expired_token":
		return c.restartPending(ctx, p, i18n.T(l, "connector-github.code_expired"))
	case r.Error == "access_denied":
		return c.restartPending(ctx, p, i18n.T(l, "connector-github.access_denied"))
	default:
		return c.restartPending(ctx, p, i18n.T(l, "connector-github.not_authorized", i18n.Args{"reason": i18n.Verbatim(r.Error)}))
	}
	cred, err := c.savePendingToken(ctx, p, r.AccessToken)
	if errors.Is(err, errDeviceLoginStale) {
		c.mu.Lock()
		prompt, _ := c.pendingPromptLocked(l, p)
		c.mu.Unlock()
		return prompt, nil
	}
	if err != nil {
		return connectorwire.Prompt{}, err
	}
	c.check(ctx)
	st := c.Status(ctx)
	c.mu.Lock()
	if c.source != SourceDevice {
		c.mu.Unlock()
		return chooseDevicePrompt(l), nil
	}
	if c.acct.cred != cred {
		c.mu.Unlock()
		return connectorwire.Prompt{Step: "device", Error: notSignedIn}, nil
	}
	c.mu.Unlock()
	if st.State != connectorwire.StateOK {
		return connectorwire.Prompt{Step: "device", Error: st.Error}, nil
	}
	return connectorwire.Prompt{Done: true, Account: st.Account}, nil
}

func (c *Connector) savePendingToken(ctx context.Context, pending *devicePending, token string) (uint64, error) {
	c.saving.Lock()
	defer c.saving.Unlock()
	c.deviceState(ctx)
	c.mu.Lock()
	if c.source != SourceDevice || c.pending != pending {
		c.mu.Unlock()
		return 0, errDeviceLoginStale
	}
	store, next := c.secrets, c.dev
	if store == nil {
		c.mu.Unlock()
		return 0, errors.New("no secrets store")
	}
	next.Token = token
	raw, err := json.Marshal(next)
	if err != nil {
		c.mu.Unlock()
		return 0, err
	}
	c.devSavingToken = true
	c.mu.Unlock()
	err = store.Save(ctx, raw)
	c.mu.Lock()
	clearQueued := !c.devSavingToken
	c.devSavingToken = false
	if err != nil {
		c.mu.Unlock()
		return 0, err
	}
	if c.source != SourceDevice || c.pending != pending {
		if clearQueued {
			c.mu.Unlock()
			return 0, errDeviceLoginStale
		}
		restore, err := json.Marshal(c.dev)
		c.mu.Unlock()
		if err == nil {
			err = store.Save(ctx, restore)
		}
		if err != nil {
			return 0, err
		}
		return 0, errDeviceLoginStale
	}
	c.dev.Token, c.devLoaded, c.devUnreadable = token, true, false
	c.pending = nil
	cred := c.newCredential(token)
	c.mu.Unlock()
	return cred, nil
}

func (c *Connector) restartPending(ctx context.Context, p *devicePending, why string) (connectorwire.Prompt, error) {
	l := i18n.From(ctx)
	c.mu.Lock()
	if prompt, active := c.pendingPromptLocked(l, p); !active {
		c.mu.Unlock()
		return prompt, nil
	}
	c.mu.Unlock()
	next, err := c.fetchDeviceCode(ctx)
	if err != nil {
		return connectorwire.Prompt{}, err
	}
	c.mu.Lock()
	if prompt, active := c.pendingPromptLocked(l, p); !active {
		c.mu.Unlock()
		return prompt, nil
	}
	c.pending = &next
	prompt := next.prompt(l, why)
	c.mu.Unlock()
	return prompt, nil
}

// Logout forgets the device flow's token. A computer's gh login is not
// the hub's to end: choosing another source leaves it (source.go).
func (c *Connector) Logout(ctx context.Context) error {
	if err := c.forgetDevice(ctx); err != nil {
		return err
	}
	c.check(ctx)
	return nil
}

func (c *Connector) forgetDevice(ctx context.Context) error {
	c.mu.Lock()
	c.pending = nil
	saving := c.devSavingToken
	c.devSavingToken = false
	c.mu.Unlock()
	c.deviceState(ctx)
	c.mu.Lock()
	had := c.dev.Token != "" || saving || c.devSavingToken
	c.devSavingToken = false
	if c.source == SourceDevice {
		c.newCredential("")
	}
	c.pending = nil
	// With the token in memory, in one step: a read between the two would take the kept one for a new sign-in and
	// put it back (tokenNow).
	c.dev.Token = ""
	c.mu.Unlock()
	if !had {
		return nil
	}
	return c.saveDevice(ctx, func(d *deviceLogin) { d.Token = "" })
}

// postForm posts to GitHub's web host (the device flow is not the API's), answers as JSON.
func (c *Connector) postForm(ctx context.Context, path string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.web+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		// Transport errors may contain a proxy address or credentials, which Scrub only masks for GitHub tokens.
		// Keep the remediation, not the underlying network diagnostic. Response read errors remain scrubbed below.
		return i18n.Err("connector-github.device_unreachable")
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusBadRequest && resp.StatusCode != http.StatusUnauthorized {
		return fmt.Errorf("GitHub %s: %d", path, resp.StatusCode)
	}
	if readErr != nil {
		return fmt.Errorf("GitHub %s: read response: %s", path, Scrub(readErr.Error()))
	}
	return json.Unmarshal(raw, out)
}
