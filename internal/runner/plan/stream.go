package plan

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// event is one line of the program's output, as far as it is used here
// (--output-format stream-json). The names are Claude Code's.
type event struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`

	// system, init
	SessionID  string   `json:"session_id"`
	Tools      []string `json:"tools"`
	MCPServers []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	} `json:"mcp_servers"`
	SlashCommands []string `json:"slash_commands"`
	Skills        []string `json:"skills"`
	Version       string   `json:"claude_code_version"`
	// system, thinking_tokens: a guess of the program's
	ThinkingDelta int64 `json:"estimated_tokens_delta"`

	// assistant, user
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	// Error is what went wrong with an answer, in one word like rate_limit.
	Error string `json:"error"`

	// stream_event
	Event struct {
		Type    string `json:"type"`
		Message struct {
			Model string          `json:"model"`
			Usage json.RawMessage `json:"usage"`
		} `json:"message"`
		Delta struct {
			Text        string `json:"text"`
			Thinking    string `json:"thinking"`
			Signature   string `json:"signature"`
			PartialJSON string `json:"partial_json"`
		} `json:"delta"`
		// Block is what begins. Data is thinking that nobody can read.
		Block struct {
			Data string `json:"data"`
		} `json:"content_block"`
		Usage json.RawMessage `json:"usage"`
	} `json:"event"`

	// result
	IsError        bool                  `json:"is_error"`
	APIErrorStatus int                   `json:"api_error_status"`
	Result         string                `json:"result"`
	ModelUsage     map[string]modelUsage `json:"modelUsage"`

	// rate_limit_event
	Limit *limitInfo `json:"rate_limit_info"`

	// control_response
	Response struct {
		Subtype   string `json:"subtype"`
		RequestID string `json:"request_id"`
		Error     string `json:"error"`
		Response  struct {
			Account *account `json:"account"`
		} `json:"response"`
	} `json:"response"`
}

// account is the login that the program is about to use, by its own words.
type account struct {
	Email            string `json:"email"`
	TokenSource      string `json:"tokenSource"`
	APIKeySource     string `json:"apiKeySource"`
	SubscriptionType string `json:"subscriptionType"`
	APIProvider      string `json:"apiProvider"`
}

// modelUsage is what a whole conversation has used of one model. It goes on
// from the last total when a conversation is resumed.
type modelUsage struct {
	Input      int64 `json:"inputTokens"`
	Output     int64 `json:"outputTokens"`
	CacheRead  int64 `json:"cacheReadInputTokens"`
	CacheWrite int64 `json:"cacheCreationInputTokens"`
}

// limitInfo is how the subscription stands, as the provider said with an
// answer. "Overage" is what claude.ai calls extra usage: it is paid per token.
type limitInfo struct {
	Status      string  `json:"status"` // allowed, allowed_warning or rejected
	ResetsAt    int64   `json:"resetsAt"`
	Kind        string  `json:"rateLimitType"`
	Utilization float64 `json:"utilization"`
	Windows     map[string]struct {
		Utilization float64 `json:"utilization"`
	} `json:"unifiedWindows"`
	ExtraStatus   string `json:"overageStatus"`
	ExtraOffWhy   string `json:"overageDisabledReason"`
	ExtraEnabled  *bool  `json:"overageEnabled"`
	UsingExtra    bool   `json:"isUsingOverage"`
	ExtraInUse    bool   `json:"overageInUse"`
	ErrorCode     string `json:"errorCode"`
	ExtraResetsAt int64  `json:"overageResetsAt"`
}

// extra is whether answers may be paid for per token.
type extra int

const (
	extraUnknown extra = iota
	extraOff
	extraOn     // it is switched on, and would begin where the plan ends
	extraBilled // it pays for the answers now
)

func (l *limitInfo) extra() extra {
	switch {
	case l.UsingExtra || l.ExtraInUse || l.Kind == "overage" && l.Status != "rejected":
		return extraBilled
	case l.ExtraEnabled != nil && *l.ExtraEnabled, l.ExtraStatus != "" && l.ExtraStatus != "rejected",
		// It is on and rests: until somebody pays, or until a day comes.
		l.ExtraOffWhy == "out_of_credits", l.ExtraOffWhy == "org_level_disabled_until":
		return extraOn
	case l.ExtraEnabled != nil, l.ExtraStatus == "rejected" && slices.Contains(switchedOff, l.ExtraOffWhy):
		return extraOff
	}
	return extraUnknown
}

// switchedOff are the provider's reasons that say that a person has to switch
// extra usage on before it pays for anything. Every other one, also one that is
// new, leaves the question open.
var switchedOff = []string{"org_level_disabled", "member_level_disabled", "seat_tier_level_disabled", "overage_not_provisioned"}

// name is the limit in the words of claude.ai.
func (l *limitInfo) name() string {
	switch l.Kind {
	case "five_hour":
		return "5-hour limit"
	case "seven_day", "seven_day_overage_included":
		return "weekly limit"
	case "seven_day_opus", "seven_day_sonnet":
		return "weekly limit for this model"
	}
	return "limit"
}

func (l *limitInfo) reset() time.Time {
	if l.ResetsAt <= 0 {
		return time.Time{}
	}
	return time.Unix(l.ResetsAt, 0)
}

// maxLine is the longest line of the program that is read. A tool's answer
// comes back in one, and those are bounded far below this.
const maxLine = 32 << 20

// events reads the program's output until it ends. A line that is no event is
// passed over: a program may print what it likes.
func events(r io.Reader, take func(event) error) error {
	in := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := readLine(in)
		if len(bytes.TrimSpace(line)) > 0 {
			var e event
			if json.Unmarshal(line, &e) == nil && e.Type != "" {
				if err := take(e); err != nil {
					return err
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func readLine(in *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := in.ReadSlice('\n')
		if len(line)+len(part) > maxLine {
			return nil, fmt.Errorf("the program printed a line of more than %d bytes", maxLine)
		}
		line = append(line, part...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}

// offers says what is wrong with what the program has at hand, or nothing. The
// agent may have our tools and nothing else: anything more would act on this
// machine, or on the owner's account.
func (e event) offers(tools []string) string {
	var bad []string
	got := slices.Sorted(slices.Values(e.Tools))
	want := slices.Sorted(slices.Values(tools))
	if !slices.Equal(got, want) {
		bad = append(bad, fmt.Sprintf("its tools are [%s] and not [%s]", clip(strings.Join(got, " ")), strings.Join(want, " ")))
	}
	servers := 0
	if len(tools) > 0 {
		servers = 1
	}
	if len(e.MCPServers) != servers {
		bad = append(bad, fmt.Sprintf("it has %d MCP servers", len(e.MCPServers)))
	}
	for _, s := range e.MCPServers {
		if s.Name != serverName || s.Status != "connected" {
			bad = append(bad, fmt.Sprintf("the MCP server %s is %s", clip(s.Name), clip(s.Status)))
		}
	}
	if len(e.SlashCommands)+len(e.Skills) > 0 {
		bad = append(bad, "it has skills or commands")
	}
	return strings.Join(bad, ", ")
}

func clip(s string) string {
	s = oneLine(s)
	if r := []rune(s); len(r) > 300 {
		return string(r[:300]) + "…"
	}
	return s
}
