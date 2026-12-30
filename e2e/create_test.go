//go:build e2e

// create_test.go proves the web app's New deliverable form end to end, through
// public surfaces only: the page is the app's shell, its submit goes through
// the JSON API with the headers a browser and the app send, and the list the
// Deliverables page reads shows the result. Nothing here writes to the store
// directly.
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// postForm submits an urlencoded form the way a browser does — including the
// Origin and Sec-Fetch-Site headers a browser sends — without following the
// redirect, and returns the status and Location.
func postForm(t *testing.T, base, path string, form url.Values) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, base+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("build request for %s: %v", path, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", base)
	req.Header.Set("Sec-Fetch-Site", "same-origin")

	jar, _ := cookiejar.New(nil)
	client := &http.Client{
		Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, resp.Header.Get("Location")
}

// TestDeclareDeliverableFromTheWebApp follows one person through the form: a
// declaration, a refusal under its field, and a forged cross-site submit.
func TestDeclareDeliverableFromTheWebApp(t *testing.T) {
	ctx := context.Background()

	st := store.OpenTestStore(t)
	handler, _, err := api.NewServer(st, api.Config{BootstrapToken: bootstrapToken, WebOpen: true})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()

	admin := cli.NewClient(cli.Config{ServerURL: srv.URL, Token: bootstrapToken})
	if _, _, err := admin.CreateProject(ctx, model.CreateProjectInput{
		ID: "proj", Name: "Proj", Key: "WL",
	}); err != nil {
		t.Fatalf("create project: %v", err)
	}

	for _, path := range []string{"/projects/proj/deliverables", "/projects/proj/deliverables/new", "/projects/proj/milestones"} {
		if code, body := getPage(t, srv.URL+path); code != http.StatusOK || strings.Contains(body, `<nav aria-label="Primary"`) {
			t.Fatalf("GET %s = %d, want the web app's shell:\n%s", path, code, body)
		}
	}

	declare := func(site string, in model.CreateDeliverableInput) (int, string) {
		t.Helper()
		body, err := json.Marshal(in)
		if err != nil {
			t.Fatalf("encode deliverable: %v", err)
		}
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/projects/proj/deliverables", bytes.NewReader(body))
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Requested-With", "lode-web")
		req.Header.Set("Sec-Fetch-Site", site)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("declare deliverable: %v", err)
		}
		defer resp.Body.Close()
		respBody, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(respBody)
	}

	if code, body := declare("same-origin", model.CreateDeliverableInput{
		Name: "Casualty datapackage", Description: "Frictionless datapackage of verified records.",
		URL: "https://example.org/data/casualties",
	}); code != http.StatusCreated {
		t.Fatalf("declare = %d, want 201: %s", code, body)
	}

	code, body := declare("same-origin", model.CreateDeliverableInput{Description: "no name"})
	var refusal model.ErrorResponse
	if err := json.Unmarshal([]byte(body), &refusal); err != nil {
		t.Fatalf("decode refusal: %v (body %s)", err, body)
	}
	if code != http.StatusUnprocessableEntity || refusal.Fields["name"] != "A name is required." {
		t.Fatalf("nameless declaration = %d %s, want 422 with the reason on name", code, body)
	}

	if code, body := declare("cross-site", model.CreateDeliverableInput{Name: "forged"}); code != http.StatusForbidden {
		t.Fatalf("cross-site declaration = %d, want 403: %s", code, body)
	}

	// Exactly the one deliverable that was meant to land.
	var list model.DeliverableListResponse
	code, body = getAuthed(t, srv.URL+"/api/v1/projects/proj/deliverables", bootstrapToken)
	if err := json.Unmarshal([]byte(body), &list); err != nil || code != http.StatusOK {
		t.Fatalf("list deliverables = %d, %v: %s", code, err, body)
	}
	if len(list.Deliverables) != 1 || list.Deliverables[0].ID != "WL-DEL-1" || list.Deliverables[0].URL != "https://example.org/data/casualties" {
		t.Fatalf("deliverables = %+v, want the one declared", list.Deliverables)
	}
}
