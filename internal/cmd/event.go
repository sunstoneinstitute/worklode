package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/buildinfo"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

func newEventCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "event",
		Short: "The ordered event log: tail, subscriber status, admin seek",
	}
	cmd.AddCommand(newEventTailCmd(), newEventSubscribersCmd(), newEventSeekCmd())
	return cmd
}

func newEventTailCmd() *cobra.Command {
	var typ, project, task string
	var since time.Duration
	var limit int
	var after int64
	var follow bool
	cmd := &cobra.Command{
		Use:         "tail",
		Annotations: remote(),
		Short:       "List recent events, newest last (--follow to keep watching)",
		Args:        cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, cfg, err := newAPIClientWithConfig(cmd)
			if err != nil {
				return err
			}
			if follow {
				if since > 0 || limit > 0 {
					return errors.New("--since and --limit bound the one-shot read; use --after to replay with --follow")
				}
				sock, err := cli.EventBusSocket(cfg.ServerURL)
				if err != nil {
					return err
				}
				sub := model.EventBusSubscription{Type: typ, Project: project, Task: task}
				if cmd.Flags().Changed("after") {
					sub.After = &after
				}
				bus := cli.EventBus{Socket: sock, Release: buildinfo.Version, Start: cli.StartEventBus}
				return followEvents(cmd, bus, sub)
			}
			if project != "" || task != "" {
				return errors.New("--project and --task narrow --follow only")
			}
			f := model.EventListParams{Type: typ, After: after}
			// Without --after this is a real tail: the newest events.
			f.Latest = !cmd.Flags().Changed("after")
			if since > 0 {
				f.Since = time.Now().Add(-since).UTC().Format(time.RFC3339)
			}
			want := limit
			if want <= 0 {
				want = eventTailDefault
			}
			var resp model.EventListResponse
			if f.Latest {
				// One request: the server returns the newest page, capped at its page size.
				n := min(want, eventTailDefault)
				f.Limit = &n
				resp, _, err = c.ListEvents(cmd.Context(), f)
			} else {
				resp, err = readEvents(cmd.Context(), c, f, want)
			}
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				return printJSON(cmd, resp)
			}
			cli.EventTable(cmd.OutOrStdout(), resp.Events)
			return nil
		},
	}
	cmd.Flags().StringVar(&typ, "type", "", "filter to this event type")
	cmd.Flags().DurationVar(&since, "since", 0, "only events received within this duration (e.g. 2h); not with --follow")
	cmd.Flags().IntVar(&limit, "limit", 0, "max events returned, 200 at most (default 200); the newest ones unless --after is given; not with --follow")
	cmd.Flags().Int64Var(&after, "after", 0, "only events after this event id; with --follow, replay them first")
	cmd.Flags().StringVar(&project, "project", "", "with --follow, only this project's events")
	cmd.Flags().StringVar(&task, "task", "", "with --follow, only this task's events")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false,
		"keep watching through the local event bus, printing events as they arrive")
	return cmd
}

// eventTailDefault is how many events `lode event tail` prints when --limit
// is not given: one full page at the server's cap.
const eventTailDefault = 200

// readEvents pages GET /api/v1/events on next_after (WL-REQ-1921) until it
// holds want events or the server reports the commit horizon. A page can hold
// fewer events than asked for while more follow, because the server leaves
// out the ones the caller may not read (WL-RULE-1918).
func readEvents(ctx context.Context, c *cli.Client, p model.EventListParams, want int) (model.EventListResponse, error) {
	out := model.EventListResponse{Events: []model.Event{}}
	for len(out.Events) < want {
		n := want - len(out.Events)
		p.Limit = &n
		resp, _, err := c.ListEvents(ctx, p)
		if err != nil {
			return out, err
		}
		out.Events = append(out.Events, resp.Events...)
		if resp.NextAfter == 0 {
			break
		}
		out.NextAfter, p.After = resp.NextAfter, resp.NextAfter
	}
	return out, nil
}

// followEvents is `lode event tail --follow` (WL-REQ-1920): it subscribes to
// the local event bus with sub and prints each event it sends, as a row or,
// under --json, as NDJSON of the event and its attribution.
func followEvents(cmd *cobra.Command, bus cli.EventBus, sub model.EventBusSubscription) error {
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	out := cmd.OutOrStdout()
	enc := json.NewEncoder(out)
	asJSON := jsonOut(cmd)
	if !asJSON {
		cli.EventStreamHeader(out)
	}
	last := sub.After
	err := bus.Follow(ctx, sub, func(f model.EventStreamFrame) error {
		last = &f.ID
		if asJSON {
			return enc.Encode(f)
		}
		cli.EventStreamRow(out, f.Event)
		return nil
	})
	switch {
	// Ctrl-C is how a follow ends, so it is a success.
	case errors.Is(err, context.Canceled) && ctx.Err() != nil:
		return nil
	// The bus closing the connection is not: name the last event delivered
	// so a supervisor can restart the follow with --after.
	case errors.Is(err, cli.ErrEventBusClosed) && last != nil:
		return fmt.Errorf("%w; last event id %d, resume with --after %d", err, *last, *last)
	// Events may have been missed, and with none delivered there is no id to
	// name: the caller must pick one.
	case errors.Is(err, cli.ErrEventBusClosed):
		return fmt.Errorf("%w; restart with --after <id of the last event you have>", err)
	}
	return err
}

func newEventSubscribersCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "subscribers",
		Annotations: remote(),
		Short:       "Show subscriber offsets, lag, and lock holder",
		Long: "Show each event subscriber's offsets, its lag, and the database connection\n" +
			"that holds its lock.\n\n" +
			"LAG is the newest committed event id minus the acked offset. 0 means the\n" +
			"subscriber has handled every event committed so far. It is a distance between\n" +
			"log positions, not a count of events.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			resp, raw, err := c.EventSubscribers(cmd.Context())
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.EventSubscriberTable(cmd.OutOrStdout(), resp.Subscribers)
			return nil
		},
	}
}

func newEventSeekCmd() *cobra.Command {
	var to int64
	cmd := &cobra.Command{
		Use:         "seek <name>",
		Annotations: remote(),
		Short:       "Move a subscriber's offsets (admin; a replay relies on handler idempotency)",
		Args:        cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			status, raw, err := c.SeekEventSubscriber(cmd.Context(), args[0], to)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.EventSubscriberTable(cmd.OutOrStdout(), []model.EventSubscriberStatus{status})
			fmt.Fprintln(cmd.ErrOrStderr(),
				"warning: seeking backward replays events between the new offset and the old one — safe only because subscriber handlers are idempotent")
			return nil
		},
	}
	cmd.Flags().Int64Var(&to, "to", 0, "offset to seek to")
	cmd.MarkFlagRequired("to")
	return cmd
}
