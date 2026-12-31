package api_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// intakeTest is a server with an intake project and the people around it: ada
// pitches, rob is on the Crew too, admin administers and bot is an agent.
type intakeTest struct {
	*testing.T
	h      http.Handler
	tokens map[string]string
}

func newIntakeTest(t *testing.T) *intakeTest {
	t.Helper()
	st := newTestStore(t)
	createProject(t, st, "intake")
	it := &intakeTest{T: t, tokens: map[string]string{
		"admin": seedActor(t, st, "admin", "human", "Admin", true),
		"bot":   seedActor(t, st, "bot", "agent", "Bot", false),
		"ada":   humanToken(t, st, "ada", "", nil),
		"rob":   humanToken(t, st, "rob", "", nil),
	}}
	store.SeedCrewForTests(t, st, "intake", "ada", "rob", "admin")
	var err error
	if it.h, _, err = api.NewServer(st, api.Config{WebOpen: true, IntakeProject: "intake"}); err != nil {
		t.Fatalf("new server: %v", err)
	}
	return it
}

func (it *intakeTest) do(who, method, path string, body any) *httptest.ResponseRecorder {
	it.Helper()
	return doReq(it.T, it.h, method, path, it.tokens[who], body)
}
