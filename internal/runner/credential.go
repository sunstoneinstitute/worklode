package runner

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/githubauth"
)

// Credential returns GitHub's token. It is asked for on every use, because an
// App's token lasts an hour and a night lasts longer.
type Credential func(context.Context) (string, error)

// FixedToken is a token that never changes, for tests and trials.
func FixedToken(token string) Credential {
	return func(context.Context) (string, error) {
		if token == "" {
			return "", errors.New("the GitHub token is empty")
		}
		return token, nil
	}
}

// appTokenAge is how old an App's token gets before the next one is asked for.
// It lasts an hour, and one push may take a while.
const appTokenAge = 30 * time.Minute

// AppToken acts on repo ("owner/name") as a GitHub App. What the agents make
// then carries the App's name on GitHub, so CI can tell it from a person's work.
func AppToken(app *githubauth.AppAuth, repo string, now func() time.Time) Credential {
	var mu sync.Mutex
	var token string
	var at time.Time
	return func(ctx context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if token != "" && now().Sub(at) < appTokenAge {
			return token, nil
		}
		asked := now()
		next, err := app.InstallationToken(ctx, repo)
		if err != nil {
			return "", err
		}
		token, at = next, asked
		return token, nil
	}
}

// redactor takes credentials out of text that will be shown.
type redactor struct {
	mu      sync.Mutex
	secrets []string
}

// add remembers a secret. Only the newest ones can still turn up.
func (r *redactor) add(secrets ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range secrets {
		if s != "" && !strings.Contains(strings.Join(r.secrets, "\n"), s) {
			r.secrets = append(r.secrets, s)
		}
	}
	r.secrets = r.secrets[max(0, len(r.secrets)-20):]
}

func (r *redactor) clean(s string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, secret := range r.secrets {
		s = strings.ReplaceAll(s, secret, "***")
	}
	return s
}
