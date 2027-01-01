package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	rules "github.com/sunstoneinstitute/worklode/internal/run"
	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// longOutage is how long the server may be away before the service says so.
const longOutage = 10 * time.Minute

// rivalPasses is how many passes another machine has to see that this one has
// taken a run, or to begin its own: two minutes, as a rule.
const rivalPasses = 8

// service drives one run after another for one repository.
type service struct {
	cmd    *cobra.Command
	o      serveOptions
	getenv func(string) string // the environment as it was at the start
	sigs   <-chan os.Signal
	say    func(string)

	// tried are the runs of the state directory that were taken without asking
	// the server. From then on the server's word counts.
	tried map[int64]bool
	told  map[string]string // what was said last, by subject
	night nightCap
	since time.Time // since when the server does not answer
	took  time.Time // when it began to drive the run that it drives
}

// serveAll drives runs until a signal comes. It says at once what is wrong with
// its own flags and credentials. Anything else may pass, and is tried again.
func serveAll(ctx context.Context, cmd *cobra.Command, o serveOptions, getenv func(string) string, sigs <-chan os.Signal, say func(string)) error {
	var err error
	if o.stateDir, err = stateDir(o.stateDir); err != nil {
		return err
	}
	s := &service{cmd: cmd, o: o, getenv: getenv, sigs: sigs, say: say, tried: map[int64]bool{}, told: map[string]string{},
		night: nightCap{micros: o.maxBudget, onPlan: o.plan.on, began: map[int64]time.Time{}}}
	s.o.night = s.room
	creds, _, _, err := s.connect()
	if err != nil {
		return err
	}
	if _, _, err := o.check(creds); err != nil {
		return err
	}
	if err := o.whose(ctx, say); err != nil {
		return err
	}
	if err := cmp.Or(o.signedIn(ctx, creds), s.permitted(ctx)); err != nil {
		if left, _ := runner.Unfinished(o.stateDir, o.githubRepo); len(left) == 0 {
			return err
		}
	}
	return s.run(ctx)
}

func (s *service) run(ctx context.Context) error {
	waiting, last := false, int64(0)
	done := map[int64]bool{} // the runs of this round
	for {
		found, left := s.look(ctx)
		if left {
			return nil
		}
		found = slices.DeleteFunc(found, func(id int64) bool { return done[id] })
		if len(found) > 0 {
			// One at a time: what it spends counts for the next one. And each
			// once, so that one that is over and still found does not keep the
			// service busy.
			id := found[0]
			done[id] = true
			left, err := s.serve(ctx, id)
			switch {
			case left, ctx.Err() != nil, errors.Is(err, runner.ErrOpenServer):
				return err
			case err != nil:
				s.skip(id, err)
			default:
				delete(s.told, strconv.FormatInt(id, 10))
				if id != last {
					waiting, last = false, id
				}
			}
			continue
		}
		clear(done)
		if !waiting {
			s.say("Waiting for a run in " + s.o.githubRepo + ".")
			waiting = true
		}
		select {
		case <-s.sigs:
			s.say("Leaving.")
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.o.askEvery):
		}
	}
}

// connect reads the credentials again: a night is long, and tokens change.
func (s *service) connect() (map[string]string, *cli.Client, cli.Config, error) {
	return connect(s.cmd, s.o, s.getenv)
}

// serve drives one run until it is over or a signal comes.
func (s *service) serve(ctx context.Context, id int64) (left bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	creds, c, cfg, err := s.connect()
	if err != nil {
		return false, err
	}
	s.o.runID, s.took = id, time.Now()
	d, err := newServed(ctx, s.o, creds, c, cfg, s.say)
	if err != nil {
		return false, err
	}
	defer d.close()
	go d.prices.keep(ctx, time.Hour)
	return drive(ctx, d.runner, s.sigs, s.o.stop, s.say)
}

// look returns the runs to try, in order. left is set when a signal came.
func (s *service) look(ctx context.Context) (found []int64, left bool) {
	// Agents that the last runner left here need one also while the server is
	// away.
	own, err := runner.Unfinished(s.o.stateDir, s.o.githubRepo)
	s.trouble("state", err)
	for _, id := range own {
		if !s.tried[id] {
			s.tried[id] = true
			return []int64{id}, false
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type answer struct {
		runs   []model.Run
		recent []nightRun
		now    time.Time
		err    error
	}
	got := make(chan answer, 1)
	go func() {
		runs, recent, now, err := s.ask(ctx)
		got <- answer{runs, recent, now, err}
	}()
	select {
	case <-s.sigs:
		s.say("Leaving.")
		return nil, true
	case a := <-got:
		if s.reached(a.err); a.err != nil {
			return nil, false
		}
		found := s.pick(a.runs, a.recent, runner.Name(s.o.stateDir), a.now)
		if len(found) == 0 {
			return nil, false
		}
		// Without a permission only what is under way here goes on.
		what, err := "github", s.permitted(ctx)
		if err == nil && s.o.plan.on {
			delete(s.told, what)
			what, err = "login", s.signedIn(ctx)
		}
		if s.trouble(what, err); err != nil {
			return slices.DeleteFunc(found, func(id int64) bool { return !slices.Contains(own, id) }), false
		}
		delete(s.told, what)
		return found, false
	}
}

// permitted reports what GitHub refuses the runner that a night needs. Any
// other trouble with GitHub may pass, and is no answer.
func (s *service) permitted(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	creds, _, _, err := s.connect()
	if err != nil {
		return nil // whoever drives the run says so
	}
	access, err := githubCredential(s.o, creds)
	if err != nil {
		return nil
	}
	gh, err := s.o.github(access)
	if err != nil {
		return err
	}
	var no *runner.RefusedError
	if err := gh.Ready(ctx); errors.As(err, &no) {
		return no
	}
	return nil
}

// signedIn says why no agent could work on the owner's plan. A run that is
// taken without a login ends at once, and somebody started it for nothing.
func (s *service) signedIn(ctx context.Context) error {
	creds, _, _, err := s.connect()
	if err != nil {
		return nil // whoever drives the run says so
	}
	return s.o.signedIn(ctx, creds)
}

// ask returns the server's runs in the repository that are not over, oldest
// first, and what counts for the cap of the night. now is the server's time.
func (s *service) ask(ctx context.Context) (runs []model.Run, recent []nightRun, now time.Time, err error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	_, c, _, err := s.connect()
	if err != nil {
		return nil, nil, now, err
	}
	list, _, err := c.ListRuns(ctx, model.RunListParams{Limit: maxListedRuns})
	if err != nil {
		return nil, nil, now, err
	}
	list.Runs = slices.DeleteFunc(list.Runs, func(r model.Run) bool { return r.State != model.RunActive && r.OpenAttempts == 0 })
	if len(list.Runs) == 0 {
		return nil, nil, now, nil
	}
	here, err := s.projects(ctx, c)
	if err != nil {
		return nil, nil, now, err
	}
	list.Runs = slices.DeleteFunc(list.Runs, func(r model.Run) bool {
		return len(r.Limits.Projects) == 0 || slices.ContainsFunc(r.Limits.Projects, func(p string) bool { return !slices.Contains(here, p) })
	})
	if len(list.Runs) == 0 {
		return nil, nil, now, nil
	}
	slices.SortFunc(list.Runs, func(a, b model.Run) int { return int(a.ID - b.ID) })
	now = c.ServerNow()
	recent, err = s.night.recent(ctx, c, here, now)
	return list.Runs, recent, now, err
}

// projects returns those that work in the repository.
func (s *service) projects(ctx context.Context, c *cli.Client) (here []string, err error) {
	projects, _, err := c.ListProjects(ctx)
	for _, p := range projects.Projects {
		if slices.ContainsFunc(p.Repos, func(r model.RepoMapping) bool { return strings.EqualFold(r.Repo, s.o.githubRepo) }) {
			here = append(here, p.ID)
		}
	}
	return here, err
}

// room asks whether a run that this runner drives still fits into the night. It
// is asked until the run has a task: until then another machine may think that
// nobody drives it, and begin another run.
//
// Two machines may take a run each at the same moment, and the one with the
// smaller number goes on. The other may have been let in just before, so this
// one waits until that has seen it, or has begun.
func (s *service) room(ctx context.Context, c *cli.Client, r model.Run) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	notYet := func(err error) error {
		return fmt.Errorf("%w: what the last runs spent is not known: %w", runner.ErrNotYet, err)
	}
	here, err := s.projects(ctx, c)
	if err != nil {
		return notYet(err)
	}
	now := c.ServerNow()
	recent, err := s.night.recent(ctx, c, here, now)
	if err != nil {
		return notYet(err)
	}
	name := runner.Name(s.o.stateDir)
	if err := s.night.refuse(r, recent, name, now, false); err != nil {
		return err
	}
	if time.Since(s.took) < rivalPasses*s.o.interval {
		if err := s.night.refuse(r, recent, name, now, true); err != nil {
			return fmt.Errorf("%w: another machine takes a run at this moment. %w", runner.ErrNotYet, err)
		}
	}
	return nil
}

// pick leaves out what another runner drives and what this one must refuse. The
// runs that this state directory drove before come first.
func (s *service) pick(runs []model.Run, recent []nightRun, name string, now time.Time) (found []int64) {
	var others []int64
	for _, r := range runs {
		no := cmp.Or(runner.CheckPayment(r, s.o.plan.on), runner.CheckPolicy(r, rules.PolicyVersion))
		if no == nil && r.State != model.RunEnded {
			if no = s.o.admit(r); no == nil {
				no = s.night.refuse(r, recent, name, now, false)
			}
		}
		switch {
		case !runner.Free(r, name, now):
		case no != nil:
			s.skip(r.ID, no)
		case r.Runner == name:
			found = append(found, r.ID)
		default:
			others = append(others, r.ID)
		}
	}
	return append(found, others...)
}

// reached takes in how a question to the server went. A short outage is nobody's
// business: nothing waits for the answer.
func (s *service) reached(err error) {
	var said *cli.ClientError
	switch {
	case err == nil:
		if s.since = (time.Time{}); s.told["server"] != "" {
			s.say("The server answers again.")
			delete(s.told, "server")
		}
	case errors.As(err, &said) && said.Status < 500:
		s.trouble("server", err) // it is there, and says no
	default:
		if s.since.IsZero() {
			s.since = time.Now()
		}
		if time.Since(s.since) >= longOutage {
			s.trouble("server", fmt.Errorf("the server has not answered for %d minutes: %w", int(longOutage.Minutes()), err))
		}
	}
}

// skip names a run that this service does not drive, and why.
func (s *service) skip(id int64, err error) {
	s.once(strconv.FormatInt(id, 10), fmt.Sprintf("Run %d is skipped: %v", id, err))
}

func (s *service) trouble(subject string, err error) {
	if err != nil {
		s.once(subject, "Trouble: "+err.Error())
	}
}

// once says a line about a subject unless it was the last one about it.
func (s *service) once(subject, line string) {
	if s.told[subject] != line {
		s.told[subject] = line
		s.say(line)
	}
}
