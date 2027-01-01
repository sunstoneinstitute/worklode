package plan

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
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
	return l.notPersonal(a.SubscriptionType, personalNames)
}

// A night draws only on what one person pays for. The use of any other
// subscription may be billed to an organization, by the seat or by the token.
//
// Claude Code 2.1.358 has the subscription of a login in two places. It stores
// a kind, and it knows no kind for Ultra: a login of that plan is a max one, or
// it has no kind at all. To the account it gives the name of the plan that the
// provider sent. A team's plan can have the same name as a person's, so the name
// alone proves nothing, and the kind is asked for before each start.
var (
	personalKinds = []string{"pro", "max"}
	personalNames = []string{"Claude Pro", "Claude Max", "Claude Ultra"}
)

// notPersonal says why a night may not draw on this subscription, or nothing.
// Of a token the program says neither its kind nor its name.
func (l Login) notPersonal(subscription string, personal []string) string {
	const only = ", and a night may only draw on a person's own (Pro, Max or Ultra)"
	switch {
	case slices.Contains(personal, subscription) || subscription == "" && l.Token != "":
		return ""
	case subscription == "":
		return "it does not say what kind of subscription it has" + only
	}
	return fmt.Sprintf("the kind of its subscription is %q", clip(subscription)) + only
}

// status asks the program itself how it is signed in, before it is used. For a
// directory it is the only place that shows a token that came from elsewhere.
// email is the address of the account, if the program names it.
func (l Login) status(ctx context.Context, program string, env []string, cwd string) (email string, err error) {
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
		Email        string `json:"email"`
		Subscription string `json:"subscriptionType"`
	}
	if jerr := json.Unmarshal(out, &said); jerr != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("ask Claude Code how it is signed in: %w", errors.Join(err, jerr))
	}
	want := "oauth_token"
	if l.Dir != "" {
		want = "claude.ai"
	}
	switch {
	case !said.LoggedIn:
		return said.Email, &refused{"Claude Code is not signed in" + l.again()}
	case said.KeySource != "" || said.Method == "api_key":
		return said.Email, &refused{"Claude Code found an API key on this machine, and that is billed per token. Take it away"}
	case said.Method != want || said.Provider != "" && said.Provider != "firstParty":
		return said.Email, &refused{fmt.Sprintf("Claude Code found another login on this machine than the one it was given (%s in place of %s). Take it away", clip(said.Method), want)}
	}
	if wrong := l.notPersonal(said.Subscription, personalKinds); wrong != "" {
		return said.Email, &refused{"Claude Code does not work with this login: " + wrong}
	}
	return said.Email, nil
}

// check looks at everything that can be known before the program is started for
// an agent: whose settings it would obey, and how it is signed in.
func (h *Host) check(ctx context.Context, dir string) (email string, err error) {
	if err := h.unmanaged(dir); err != nil {
		return "", err
	}
	return h.cfg.Login.status(ctx, h.cfg.Program, h.environment(dir), filepath.Join(dir, "cwd"))
}

func (h *Host) unmanaged(dir string) error {
	return unmanaged(cmp.Or(h.cfg.Managed, managedDir()), h.configDir(dir))
}

// managedDir is where the administrator of a machine keeps settings that Claude
// Code obeys whatever its arguments say. They can start programs on it.
func managedDir() string {
	if runtime.GOOS == "darwin" {
		return "/Library/Application Support/ClaudeCode"
	}
	return "/etc/claude-code"
}

// unmanaged refuses a machine, or an account, on which somebody else's settings
// come before ours. The program itself does not say that it found some.
//
// Of an account it does not see all. Claude Code 2.1.358 writes down what an
// organization sent only when that needs nobody's consent. Hooks, helpers and
// variables do. It obeys those too in a start like ours, and keeps no file.
func unmanaged(dir, configDir string) error {
	in, err := os.ReadDir(dir)
	switch {
	case err != nil && !missing(err):
		return &refused{"The runner cannot see whether this machine has settings of its own for Claude Code, which could start programs here: " + err.Error()}
	case len(in) > 0:
		return &refused{"This machine has settings of its own for Claude Code, which come before the runner's and could start programs here: " +
			filepath.Join(dir, in[0].Name()) + ". Take them away, or let the runner work on another machine"}
	}
	name := filepath.Join(configDir, "remote-settings.json")
	if !nothingSent(name) {
		return &refused{"An organization has sent Claude Code settings with this login, which come before the runner's and could start programs here: " + name}
	}
	return nil
}

// nothingSent reports whether the file in which the program keeps an
// organization's settings has none. With a token it asks for them at each start,
// and writes an empty object when it hears that there are none. A file that
// cannot be read counts as settings.
func nothingSent(name string) bool {
	// Not through a link, and a pipe must not hold up the night.
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return missing(err)
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return false
	}
	const most = 1 << 10 // of nothing but an empty object
	b, err := io.ReadAll(io.LimitReader(f, most+1))
	var sent map[string]json.RawMessage
	return err == nil && len(b) <= most && json.Unmarshal(b, &sent) == nil && sent != nil && len(sent) == 0
}

// hide keeps the address of the account out of what others read. With a login
// directory Claude Code tells it to the agent. It is written down because the
// next runner may push an agent's work before it has asked the program.
func (h *Host) hide(email string) {
	email = strings.TrimSpace(email)
	h.mu.Lock()
	defer h.mu.Unlock()
	if !strings.Contains(email, "@") || email == h.email {
		return
	}
	h.email = email
	if h.cfg.Hide != nil {
		h.cfg.Hide(email)
	}
	if err := writeFile(h.emailFile(), []byte(email)); err != nil {
		h.cfg.Log("write down which address to hide: " + err.Error())
	}
}

func (h *Host) emailFile() string { return filepath.Join(h.cfg.Dir, "address") }

// aSession is how the program names a conversation.
var aSession = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// forget removes conversations from a login directory, where the program keeps
// them beside those of the owner. With a token they are in the directory of the
// launch and go with it.
func (l Login) forget(sessions ...string) error {
	if l.Dir == "" {
		return nil
	}
	all := filepath.Join(l.Dir, "projects")
	projects, err := os.ReadDir(all)
	if missing(err) {
		return nil
	}
	errs := []error{err}
	for _, project := range projects {
		dir, found := filepath.Join(all, project.Name()), false
		for _, id := range sessions {
			if !project.IsDir() || !aSession.MatchString(id) {
				continue
			}
			for _, name := range []string{id + ".jsonl", id} {
				if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
					found = true
					errs = append(errs, os.RemoveAll(filepath.Join(dir, name)))
				}
			}
		}
		if found {
			_ = os.Remove(dir) // stays when there is anything else in it
		}
	}
	return errors.Join(errs...)
}

// SignedIn says why Claude Code would not work with cfg's login on this machine,
// or nil. It asks the program alone, and not the model. Of cfg it needs Program,
// Login and Managed. Dir is for what the program writes meanwhile.
func SignedIn(ctx context.Context, cfg Config) error {
	if err := cfg.Login.check(); err != nil {
		return err
	}
	if err := furnish(cfg.Dir); err != nil {
		return err
	}
	h := Host{cfg: cfg}
	_, err := h.check(ctx, cfg.Dir)
	return err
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
