package plan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Login is how the program is signed in to a person's Claude account. One of
// the two is set.
type Login struct {
	// Token is what `claude setup-token` printed.
	Token string
	// Dir is a configuration directory of Claude Code (CLAUDE_CONFIG_DIR) in
	// which that person has signed in. The program writes to it.
	Dir string
}

func (l Login) check() error {
	switch {
	case (l.Token == "") == (l.Dir == ""):
		return errors.New("give the token of claude setup-token, or a directory in which somebody signed in to Claude Code, and not both")
	case l.Dir != "":
		if !filepath.IsAbs(l.Dir) {
			return fmt.Errorf("the login directory %q is not an absolute path", l.Dir)
		}
		if info, err := os.Stat(l.Dir); err != nil || !info.IsDir() {
			return fmt.Errorf("the login directory %s is not there", l.Dir)
		}
	case strings.HasPrefix(l.Token, "sk-ant-api"):
		return errors.New("this is an API key and not the token of claude setup-token: its use is billed per token")
	case len(l.Token) < 20 || strings.ContainsAny(l.Token, " \t\r\n\x00"):
		return errors.New("this is not the token of claude setup-token")
	}
	return nil
}

// wrong says why the login that the program names is not this one, or nothing.
// It finds logins in more places than its environment, and an API key among
// them comes before a subscription. A night must never run on one of those.
func (l Login) wrong(a *account) string {
	switch {
	case a == nil:
		return "it does not say which login it uses"
	case a.APIProvider != "" && a.APIProvider != "firstParty":
		return "it uses " + clip(a.APIProvider)
	case a.APIKeySource != "" && a.APIKeySource != "none":
		return "it found an API key (" + clip(a.APIKeySource) + "), and that is billed per token"
	case l.Token != "" && a.TokenSource != "CLAUDE_CODE_OAUTH_TOKEN":
		return "it uses another login than the token it was given (" + clip(a.TokenSource) + ")"
	case l.Dir != "" && a.TokenSource != "" && a.TokenSource != "claude.ai":
		return "it uses another login than that of " + l.Dir + " (" + clip(a.TokenSource) + ")"
	}
	return ""
}

// status asks the program itself how it is signed in, before it is used. For a
// directory it is the only place that shows a token that came from elsewhere.
func (l Login) status(ctx context.Context, program string, env []string, cwd string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, "auth", "status") //nolint:gosec // the operator's program
	cmd.Env, cmd.Dir = env, cwd
	out, err := cmd.Output()
	var said struct {
		LoggedIn     bool   `json:"loggedIn"`
		Method       string `json:"authMethod"`
		Provider     string `json:"apiProvider"`
		KeySource    string `json:"apiKeySource"`
		ConfigDir    string `json:"configDirectory"`
		Subscription string `json:"subscriptionType"`
	}
	if jerr := json.Unmarshal(out, &said); jerr != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("ask Claude Code how it is signed in: %w", errors.Join(err, jerr))
	}
	want := "oauth_token"
	if l.Dir != "" {
		want = "claude.ai"
	}
	switch {
	case !said.LoggedIn:
		return &refused{"Claude Code is not signed in" + l.again()}
	case said.KeySource != "" || said.Method == "api_key":
		return &refused{"Claude Code found an API key on this machine, and that is billed per token. Take it away"}
	case said.Method != want || said.Provider != "" && said.Provider != "firstParty":
		return &refused{fmt.Sprintf("Claude Code found another login on this machine than the one it was given (%s in place of %s). Take it away", clip(said.Method), want)}
	}
	return nil
}

// SignedIn says why Claude Code would not work with this login on this machine,
// or nil. It asks the program alone, and not the model. dir is a directory for
// what the program writes meanwhile.
func SignedIn(ctx context.Context, program string, l Login, dir string) error {
	if err := l.check(); err != nil {
		return err
	}
	if err := furnish(dir); err != nil {
		return err
	}
	h := Host{cfg: Config{Program: program, Login: l}}
	return l.status(ctx, program, h.environment(dir), filepath.Join(dir, "cwd"))
}

// again is how the owner signs in again.
func (l Login) again() string {
	if l.Dir != "" {
		return ". Sign in again: CLAUDE_CONFIG_DIR=" + l.Dir + " claude auth login"
	}
	return ". Make a new token with claude setup-token"
}

// refused is a reason for which no agent may start until a person has done
// something about it.
type refused struct{ why string }

func (r *refused) Error() string { return r.why }
