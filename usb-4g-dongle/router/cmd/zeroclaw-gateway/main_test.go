package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	field   = "ZEROCLAW_providers__models__custom__telnyx__api_key="
	account = "test-account-only"
	scoped  = "ltg_sk_test-ONLY_123"
	groupID = "11111111-1111-4111-8111-111111111111"
	keyID   = "22222222-2222-4222-8222-222222222222"
	group   = `{"id":"11111111-1111-4111-8111-111111111111","name":"ufi-zeroclaw","allowed_models":["GLM-5.3"],"max_budget":2.5,"budget_duration":"30d","blocked":false,"version":1}`
	key     = `{"id":"22222222-2222-4222-8222-222222222222","name":"ufi-zeroclaw-service","token_group_id":"11111111-1111-4111-8111-111111111111","token_user_id":null,"allowed_models":["GLM-5.3"],"max_budget":2.5,"budget_duration":"30d","blocked":false,"version":1}`
	models  = `{"object":"list","data":[{"id":"GLM-5.3","capabilities":{"chat_tools":true}}]}`
	base    = "/v2/llm_token_gateway"
)

func privateFile(t *testing.T, dir, name, value string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func privateContents(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		t.Fatalf("%s mode %s", name, info.Mode())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func setup(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	privateFile(t, dir, "telnyx.env", field+account+"\n")
	return dir
}

type step struct {
	method, path, response string
	inspect                func(*http.Request)
	status                 int
	fail                   bool
	headers                http.Header
}

type transportFunc func(*http.Request) (*http.Response, error)

func (fn transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func script(t *testing.T, steps ...step) http.RoundTripper {
	t.Helper()
	index := 0
	t.Cleanup(func() {
		if index != len(steps) {
			t.Errorf("used %d of %d requests", index, len(steps))
		}
	})
	return transportFunc(func(r *http.Request) (*http.Response, error) {
		if index >= len(steps) {
			t.Fatalf("unexpected %s request to %s", r.Method, r.URL.Host)
		}
		s := steps[index]
		index++
		host, bearer := "api.telnyx.com", account
		if s.path == "/v1/models" {
			host, bearer = "llm.telnyx.com", scoped
		}
		if r.URL.Scheme != "https" || r.URL.Host != host || r.URL.Path != s.path || r.Method != s.method {
			t.Fatalf("request %d went to %s %s", index, r.Method, r.URL.Redacted())
		}
		if r.Header.Get("Authorization") != "Bearer "+bearer {
			t.Fatalf("wrong credential for %s", host)
		}
		if s.inspect != nil {
			s.inspect(r)
		}
		if s.fail {
			return nil, errors.New("private transport details must stay private")
		}
		status := s.status
		if status == 0 {
			status = 200
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(s.response)), Header: s.headers}, nil
	})
}

func list(items ...string) string {
	return `{"data":[` + strings.Join(items, ",") + `],"meta":{"page_number":1,"page_size":100,"has_more":false,"snapshot":"s"}}`
}

func data(item string) string { return `{"data":` + item + `}` }
func get(path, response string) step {
	return step{method: "GET", path: base + path, response: response}
}
func discovery() step { return step{method: "GET", path: "/v1/models", response: models} }

func TestProvisionStagesBeforeDiscoveryAndReusesItsReceipt(t *testing.T) {
	dir := setup(t)
	intent := func(r *http.Request, expected string) string {
		t.Helper()
		id := r.Header.Get("Idempotency-Key")
		state := privateContents(t, dir, "gateway-state.json")
		if id == "" || !strings.Contains(state, id) {
			t.Fatal("mutation was sent before its idempotency key was saved")
		}
		var got, want any
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(expected), &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("unexpected provisioning body: %v", got)
		}
		return id
	}
	var firstID string
	createGroup := step{method: "POST", path: base + "/token_groups", status: 201, response: data(group), inspect: func(r *http.Request) {
		firstID = intent(r, `{"name":"ufi-zeroclaw","allowed_models":["GLM-5.3"],"max_budget":2.5,"budget_duration":"30d"}`)
	}}
	keys := get("/token_keys", list())
	keys.inspect = func(r *http.Request) {
		if r.URL.Query().Get("token_group_id") != groupID {
			t.Error("key search did not select the managed group")
		}
	}
	createKey := step{method: "POST", path: base + "/token_keys", status: 201,
		response: data(strings.TrimSuffix(key, "}") + `,"token":"ltg_sk_test-ONLY_123"}`), inspect: func(r *http.Request) {
			id := intent(r, `{"name":"ufi-zeroclaw-service","token_group_id":"11111111-1111-4111-8111-111111111111","token_user_id":null,"allowed_models":["GLM-5.3"],"max_budget":2.5,"budget_duration":"30d"}`)
			if id == firstID {
				t.Error("both mutations used the same idempotency key")
			}
		}}
	check := discovery()
	check.inspect = func(*http.Request) {
		if privateContents(t, dir, "gateway.env") != field+scoped+"\n" {
			t.Error("issued token was not privately staged before discovery")
		}
	}
	transport := script(t, get("/token_groups", list(`{"id":"33333333-3333-4333-8333-333333333333","name":"some-other-account-group"}`)), createGroup, keys, createKey, check,
		get("/token_groups/"+groupID, data(group)), get("/token_keys/"+keyID, data(key)), check)
	for _, budget := range []string{"2.5", "2.500000"} {
		if err := run(dir, options{budget: budget}, transport); err != nil {
			t.Fatal(err)
		}
	}
	if privateContents(t, dir, "telnyx.env") != field+account+"\n" {
		t.Error("direct credential changed")
	}
	state := privateContents(t, dir, "gateway-state.json")
	if strings.Contains(state, scoped) || strings.Contains(state, account) {
		t.Error("credential copied into operation state")
	}
}

func TestTimedOutCreationReusesDurableKeyAndIdenticalBody(t *testing.T) {
	dir := setup(t)
	var firstID, firstBody string
	post := step{method: "POST", path: base + "/token_groups", fail: true, inspect: func(r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		id := r.Header.Get("Idempotency-Key")
		if firstID == "" {
			firstID, firstBody = id, string(body)
		}
		if id == "" || firstID != id || firstBody != string(body) {
			t.Error("retry changed its operation")
		}
		if !strings.Contains(privateContents(t, dir, "gateway-state.json"), id) {
			t.Error("request not recoverable")
		}
	}}
	transport := script(t, get("/token_groups", list()), post, get("/token_groups", list()), post)
	for i := 0; i < 2; i++ {
		err := run(dir, options{budget: "2.5"}, transport)
		if err == nil || strings.Contains(err.Error(), "private transport") {
			t.Fatalf("unsafe or missing timeout classification: %v", err)
		}
	}
}

func TestExpiredOrChangedOperationDoesNotPost(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprint(changed), func(t *testing.T) {
			dir := setup(t)
			post := step{method: "POST", path: base + "/token_groups", fail: true}
			if run(dir, options{budget: "2.5"}, script(t, get("/token_groups", list()), post)) == nil {
				t.Fatal("expected timeout")
			}
			budget := "2.50"
			if changed {
				budget = "3"
			} else {
				var state map[string]any
				if err := json.Unmarshal([]byte(privateContents(t, dir, "gateway-state.json")), &state); err != nil {
					t.Fatal(err)
				}
				state["pending"].(map[string]any)["started"] = time.Now().Add(-25 * time.Hour).UTC().Format(time.RFC3339)
				b, _ := json.Marshal(state)
				privateFile(t, dir, "gateway-state.json", string(b))
			}
			if err := run(dir, options{budget: budget}, script(t, get("/token_groups", list()))); exitCode(err) != 1 {
				t.Fatal("unsafe replay accepted")
			}
		})
	}
}

func TestFuturePendingCreateWaitsForClockWithoutChangingItsReceipt(t *testing.T) {
	dir := setup(t)
	opts := options{budget: "2.5", createGroup: true}
	post := step{method: "POST", path: base + "/token_groups", fail: true}
	if e := run(dir, opts, script(t, get("/token_groups", list()), post)); exitCode(e) != 75 {
		t.Fatal("expected simulated timeout")
	}
	var stored receipt
	if err := json.Unmarshal([]byte(privateContents(t, dir, receiptFile)), &stored); err != nil {
		t.Fatal(err)
	}
	stored.Pending.Started = time.Now().Add(12 * time.Hour).UTC()
	stored.Pending.AccountHash = "" // An older pending receipt would otherwise be migrated.
	b, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	privateFile(t, dir, receiptFile, string(b))
	if e := run(dir, opts, script(t)); exitCode(e) != 75 {
		t.Fatal("clock reversal did not request a retry")
	}
	if privateContents(t, dir, receiptFile) != string(b) {
		t.Fatal("changed the pending receipt under an older clock")
	}
	// Put the same operation back inside its validity window, representing a
	// synchronized clock. The next run must replay the original ID.
	stored.Pending.Started = time.Now().Add(-time.Minute).UTC()
	b, err = json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	privateFile(t, dir, receiptFile, string(b))
	post.fail, post.status, post.response = false, 201, data(group)
	post.inspect = func(r *http.Request) {
		if r.Header.Get("Idempotency-Key") != stored.Pending.ID {
			t.Fatal("clock recovery replaced the original operation")
		}
	}
	if err := run(dir, opts, script(t, get("/token_groups", list()), post)); err != nil {
		t.Fatal(err)
	}
}

func TestPendingGroupReconcilesAcrossSnapshotPages(t *testing.T) {
	dir := setup(t)
	if run(dir, options{budget: "2.5"}, script(t, get("/token_groups", list()), step{method: "POST", path: base + "/token_groups", fail: true})) == nil {
		t.Fatal("expected timeout")
	}
	page1 := get("/token_groups", `{"data":[{"name":"private-other-name"}],"meta":{"page_number":1,"has_more":true,"snapshot":"snapshot/one"}}`)
	page2 := get("/token_groups", `{"data":[`+group+`],"meta":{"page_number":2,"has_more":false,"snapshot":"snapshot/one"}}`)
	page2.inspect = func(r *http.Request) {
		if r.URL.Query().Get("page[snapshot]") != "snapshot/one" || r.URL.Query().Get("page[number]") != "2" {
			t.Error("lost pagination snapshot")
		}
	}
	err := run(dir, options{budget: "2.5"}, script(t, page1, page2, get("/token_keys", list(key))))
	if err == nil || !strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "private-other-name") {
		t.Fatal("lost key was not reported privately")
	}
}

func TestAmbiguousListsAndPolicyMismatchHaveNoMutations(t *testing.T) {
	for name, body := range map[string]string{
		"duplicate":          list(group, group),
		"wrong budget":       list(strings.Replace(group, "2.5", "3.5", 1)),
		"wrong model":        list(strings.Replace(group, "GLM-5.3", "other", 1)),
		"wrong period":       list(strings.Replace(group, "30d", "1d", 1)),
		"blocked":            list(strings.Replace(group, "false", "true", 1)),
		"missing page":       `{"data":[]}`,
		"missing array":      `{"meta":{"page_number":1,"has_more":false}}`,
		"missing group name": list(`{"id":"33333333-3333-4333-8333-333333333333"}`),
	} {
		t.Run(name, func(t *testing.T) {
			if err := run(setup(t), options{budget: "2.5"}, script(t, get("/token_groups", body))); err == nil {
				t.Error("accepted conflicting or incomplete inventory")
			}
		})
	}
}

func TestFilteredInventoryCannotHideAServiceKeyWithMissingGroup(t *testing.T) {
	dir := setup(t)
	row := strings.Replace(key, `"token_group_id":"`+groupID+`",`, "", 1)
	if run(dir, options{budget: "2.5"}, script(t, get("/token_groups", list(group)), get("/token_keys", list(row)))) == nil {
		t.Fatal("accepted incomplete service-key ownership metadata")
	}
}

func TestConcurrentProvisioningCannotStartASecondMutation(t *testing.T) {
	dir := setup(t)
	listing := get("/token_groups", list(group))
	listing.inspect = func(*http.Request) {
		if err := run(dir, options{budget: "2.5", createGroup: true}, script(t)); err == nil {
			t.Fatal("concurrent operation acquired the existing lock")
		}
	}
	if err := run(dir, options{budget: "2.5", createGroup: true}, script(t, listing)); err != nil {
		t.Fatal(err)
	}
}

func TestLostServiceKeyIsNeverAutomaticallyReissued(t *testing.T) {
	for _, visible := range []bool{false, true} {
		t.Run(fmt.Sprint(visible), func(t *testing.T) {
			dir := setup(t)
			var operation string
			post := step{method: "POST", path: base + "/token_keys", fail: true, inspect: func(r *http.Request) {
				id := r.Header.Get("Idempotency-Key")
				if id == "" {
					t.Fatal("missing operation ID")
				}
				if operation != "" && id != operation {
					t.Error("lost key request got a new operation ID")
				}
				operation = id
			}}
			if run(dir, options{budget: "2.5"}, script(t, get("/token_groups", list(group)), get("/token_keys", list()), post)) == nil {
				t.Fatal("expected timeout")
			}
			steps := []step{get("/token_groups/"+groupID, data(group))}
			if visible {
				steps = append(steps, get("/token_keys", list(key)))
			} else {
				post.fail = false
				post.response = data(key)
				steps = append(steps, get("/token_keys", list()), post)
			}
			err := run(dir, options{budget: "2.5"}, script(t, steps...))
			if err == nil || !strings.Contains(err.Error(), "secret") {
				t.Fatal("missing secret did not require explicit recovery")
			}
			if _, err = os.Lstat(filepath.Join(dir, "gateway.env")); !os.IsNotExist(err) {
				t.Fatal("created a bogus staged key")
			}
		})
	}
}

func TestStageFromRestoresOnlyTheOriginalBackupOfAnIssuedKey(t *testing.T) {
	dir := setup(t)
	issued := data(strings.TrimSuffix(key, "}") + `,"token":"` + scoped + `"}`)
	if err := run(dir, options{budget: "2.5"}, script(t, get("/token_groups", list(group)), get("/token_keys", list()),
		step{method: "POST", path: base + "/token_keys", status: 201, response: issued}, discovery())); err != nil {
		t.Fatal(err)
	}
	saved := privateContents(t, dir, receiptFile)
	src := filepath.Join(dir, "original-backup.env")
	if err := os.Rename(filepath.Join(dir, stageFile), src); err != nil {
		t.Fatal(err)
	}
	other := privateFile(t, dir, "other.env", field+"ltg_sk_different\n")
	if err := run(dir, options{stageFrom: other}, script(t)); err == nil {
		t.Fatal("accepted a different key with a missing stage")
	}
	d := discovery()
	d.response = `{"data":[]}`
	if err := run(dir, options{stageFrom: src}, script(t, d)); err == nil {
		t.Fatal("restored an unusable backup")
	}
	if _, err := os.Lstat(filepath.Join(dir, stageFile)); !os.IsNotExist(err) {
		t.Fatal("failed backup checks created a stage")
	}
	if err := run(dir, options{stageFrom: src}, script(t, discovery())); err != nil {
		t.Fatal(err)
	}
	if privateContents(t, dir, stageFile) != field+scoped+"\n" || privateContents(t, dir, receiptFile) != saved {
		t.Fatal("restore changed the credential or its management receipt")
	}
	privateFile(t, dir, stageFile, field+"ltg_sk_staged_conflict\n")
	if err := run(dir, options{stageFrom: src}, script(t)); err == nil || privateContents(t, dir, stageFile) != field+"ltg_sk_staged_conflict\n" {
		t.Fatal("overwrote a conflicting staged key")
	}
}

func TestStageFromRejectsUnboundBackupBeforeDiscoveryOrWriting(t *testing.T) {
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(scoped)))
	for _, tc := range []struct{ name, content string }{
		{"no receipt", ""},
		{"group only", `{"group_id":"` + groupID + `"}`},
		{"hash without key ID", `{"group_id":"` + groupID + `","key_sha256":"` + digest + `"}`},
		{"key ID without hash", `{"group_id":"` + groupID + `","key_id":"` + keyID + `"}`},
		{"malformed hash", `{"group_id":"` + groupID + `","key_id":"` + keyID + `","key_sha256":"` + strings.Repeat("z", 64) + `"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			if tc.content != "" {
				privateFile(t, dir, receiptFile, tc.content)
			}
			src := privateFile(t, dir, "candidate.env", field+scoped+"\n")
			if err := run(dir, options{stageFrom: src}, script(t)); err == nil {
				t.Fatal("staged an unbound candidate")
			}
			if _, err := os.Lstat(filepath.Join(dir, stageFile)); !os.IsNotExist(err) {
				t.Fatal("unbound restore wrote a stage")
			}
			if tc.content != "" && privateContents(t, dir, receiptFile) != tc.content {
				t.Fatal("rewrote the original receipt")
			}
			privateFile(t, dir, stageFile, field+scoped+"\n")
			if err := run(dir, options{stageFrom: src}, script(t)); err == nil {
				t.Fatal("already-staged unbound candidate reported a successful restore")
			}
			if err := run(dir, options{budget: "2.5"}, script(t)); err == nil {
				t.Fatal("unbound stage accepted for managed setup")
			}
		})
	}
}

func TestStandaloneDiscoveryChecksOnlyTheScopedPlane(t *testing.T) {
	dir := setup(t)
	privateFile(t, dir, stageFile, field+scoped+"\n")
	if err := run(dir, options{check: true}, script(t, discovery())); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"extra model":       `{"data":[{"id":"GLM-5.3","capabilities":{"chat_tools":true}},{"id":"private-other-model"}]}`,
		"wrong model":       `{"data":[{"id":"zai-org/GLM-5.3","capabilities":{"chat_tools":true}}]}`,
		"unsupported":       `{"data":[{"id":"GLM-5.3","capabilities":{"chat_tools":false}}]}`,
		"absent capability": `{"data":[{"id":"GLM-5.3"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			d := discovery()
			d.response = body
			err := run(dir, options{check: true}, script(t, d))
			if err == nil || strings.Contains(err.Error(), "private-other-model") {
				t.Fatal("unsafe discovery result")
			}
		})
	}
	if run(dir, options{budget: "2.5"}, script(t)) == nil {
		t.Fatal("claimed a budget for an externally staged token")
	}
}

func TestScopedCredentialAndAccountCredentialCannotBeExchanged(t *testing.T) {
	dir := setup(t)
	if run(dir, options{stageFrom: filepath.Join(dir, "telnyx.env")}, script(t)) == nil {
		t.Fatal("accepted broad key for inference")
	}
	privateFile(t, dir, "telnyx.env", field+scoped+"\n")
	if run(dir, options{budget: "2.5"}, script(t)) == nil {
		t.Fatal("sent scoped credential to management")
	}
	privateFile(t, dir, "gateway.env", field+account+"\n")
	if run(dir, options{check: true}, script(t)) == nil {
		t.Fatal("sent account credential to discovery")
	}
}

func TestUnusableStagedFileCannotBeReplaced(t *testing.T) {
	dir := setup(t)
	src := privateFile(t, dir, "operator.env", field+scoped+"\n")
	if err := os.Symlink("telnyx.env", filepath.Join(dir, "gateway.env")); err != nil {
		t.Fatal(err)
	}
	if run(dir, options{budget: "2.5"}, script(t)) == nil {
		t.Fatal("issued a token with a conflicting stage")
	}
	if run(dir, options{stageFrom: src}, script(t)) == nil {
		t.Fatal("wrote through stage symlink")
	}
	if privateContents(t, dir, "telnyx.env") != field+account+"\n" {
		t.Fatal("account credential changed")
	}
}

func TestGateway503AndUnauthorizedNeverRevealDetailsOrFallBack(t *testing.T) {
	dir := setup(t)
	outage := `{"errors":[{"code":"serving_unavailable","detail":"private-other-name ltg_sk_test-ONLY_123"}]}`
	mgmt := get("/token_groups", outage)
	mgmt.status = 503
	err := run(dir, options{budget: "2.5"}, script(t, mgmt))
	if err == nil || !strings.Contains(err.Error(), "503") || !strings.Contains(err.Error(), "serving_unavailable") || strings.Contains(err.Error(), "private-other") || strings.Contains(err.Error(), scoped) {
		t.Fatal("unsafe or incomplete management outage report")
	}
	privateFile(t, dir, "gateway.env", field+scoped+"\n")
	for _, status := range []int{401, 503} {
		infer := discovery()
		infer.status = status
		infer.response = outage
		err := run(dir, options{check: true}, script(t, infer))
		if err == nil || !strings.Contains(err.Error(), fmt.Sprint(status)) || strings.Contains(err.Error(), scoped) {
			t.Fatal("unsafe or incomplete inference error")
		}
	}
}

func TestRedirectCannotMoveEitherCredential(t *testing.T) {
	for _, check := range []bool{false, true} {
		t.Run(fmt.Sprint(check), func(t *testing.T) {
			dir := setup(t)
			opts := options{budget: "2.5"}
			if check {
				privateFile(t, dir, "gateway.env", field+scoped+"\n")
				opts = options{check: true}
			}
			n := 0
			transport := transportFunc(func(r *http.Request) (*http.Response, error) {
				n++
				if n > 1 {
					t.Fatal("followed a credential-bearing redirect")
				}
				return &http.Response{StatusCode: 307, Header: http.Header{"Location": {"https://sub." + r.URL.Host + "/other"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
			})
			if run(dir, opts, transport) == nil || n != 1 {
				t.Fatal("redirect did not fail closed")
			}
		})
	}
}

func TestExplicitGroupOnlyPOSTUntilInventoryReturns(t *testing.T) {
	dir := setup(t)
	offline := get("/token_groups", `{"error":"serving_unavailable"}`)
	offline.status = 503
	var firstID string
	post := step{method: "POST", path: base + "/token_groups", response: offline.response, status: 503, inspect: func(r *http.Request) {
		id := r.Header.Get("Idempotency-Key")
		if id == "" || !strings.Contains(privateContents(t, dir, "gateway-state.json"), id) {
			t.Fatal("offline POST lacked a durable receipt")
		}
		if firstID != "" && firstID != id {
			t.Error("offline POST lost its idempotency key")
		}
		firstID = id
	}}
	opts := options{budget: "2.5", createGroup: true}
	if err := run(dir, opts, script(t, offline, post)); err == nil || !strings.Contains(err.Error(), "503 (serving_unavailable)") || !strings.Contains(err.Error(), "POST") {
		t.Fatal("POST outage was not reported")
	}
	post.response = data(group)
	post.status = 201
	if err := run(dir, opts, script(t, offline, post)); err != nil {
		t.Fatal(err)
	}
	if err := run(dir, options{budget: "2.5"}, script(t, offline)); err == nil {
		t.Fatal("issued a token before inventory was readable")
	}
	if err := run(dir, opts, script(t, get("/token_groups", list(group, group)))); err == nil {
		t.Fatal("accepted duplicate group after unlisted creation")
	}
	if err := run(dir, opts, script(t, get("/token_groups", list(group)))); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "gateway.env")); !os.IsNotExist(err) {
		t.Fatal("group-only request staged a token")
	}
}

func TestHTTPFailureReportsOnlyPublicCodeAndSingleRequestUUID(t *testing.T) {
	const correlation = "89abb733-25bb-4c15-ae01-5eb3b3f31b91"
	for name, tc := range map[string]struct {
		body     string
		headers  http.Header
		wantCode bool
		wantID   bool
	}{
		"short envelope":  {`{"error":"serving_unavailable","detail":"private-account-label"}`, http.Header{"X-Request-Id": {correlation}}, true, true},
		"OpenAI envelope": {`{"error":{"code":"enforcement_unavailable","message":"ltg_sk_private"}}`, http.Header{"X-Telnyx-Request-Id": {correlation}}, true, true},
		"Telnyx envelope": {`{"errors":[{"code":"serving_unavailable","detail":"private-account-label"}],"error":{"message":"private-account-label"}}`, http.Header{"X-Request-Id": {"opaque-private-id"}, "X-Telnyx-Request-Id": {correlation}}, true, true},
		"opaque details":  {`{"error":"ltg_sk_private","request_id":"private-account-label"}`, http.Header{"X-Request-Id": {"ltg_sk_private"}, "X-Telnyx-Request-Id": {"opaque-private-id"}}, false, false},
		"multiple values": {`{"error":"opaque-private-id"}`, http.Header{"X-Request-Id": {correlation, "ltg_sk_private"}}, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			s := get("/token_groups", tc.body)
			s.status, s.headers = 503, tc.headers
			err := run(setup(t), options{budget: "20"}, script(t, s))
			if err == nil {
				t.Fatal("expected HTTP failure")
			}
			message := err.Error()
			if !strings.Contains(message, "503") || strings.Contains(message, correlation) != tc.wantID ||
				(strings.Contains(message, "serving_unavailable") || strings.Contains(message, "enforcement_unavailable")) != tc.wantCode {
				t.Fatal("incorrect public diagnostics")
			}
			for _, private := range []string{"opaque-private-id", "ltg_sk_private", "private-account-label"} {
				if strings.Contains(message, private) {
					t.Fatal("private response data was exposed")
				}
			}
		})
	}
}

func TestGroupOnlyNeverBypassesAuthorizationFailures(t *testing.T) {
	dir := setup(t)
	for _, code := range []int{401, 403, 409, 429} {
		s := get("/token_groups", `{"errors":[{"code":"unauthorized"}]}`)
		s.status = code
		if run(dir, options{budget: "2.5", createGroup: true}, script(t, s)) == nil {
			t.Fatal("group-only bypassed failed authorization or conflict")
		}
	}
}

func TestGroupOnlyCannotCreateFromAPartialInventory(t *testing.T) {
	dir := setup(t)
	first := get("/token_groups", `{"data":[`+group+`],"meta":{"page_number":1,"has_more":true,"snapshot":"one"}}`)
	second := get("/token_groups", `{"errors":[{"code":"serving_unavailable"}]}`)
	second.status = 503
	if run(dir, options{budget: "2.5", createGroup: true}, script(t, first, second)) == nil {
		t.Fatal("accepted an incomplete inventory")
	}
}

func TestPendingOperationCannotMoveAcrossAccountCredentials(t *testing.T) {
	dir := setup(t)
	if run(dir, options{budget: "2.5"}, script(t, get("/token_groups", list()), step{method: "POST", path: base + "/token_groups", fail: true})) == nil {
		t.Fatal("expected timeout")
	}
	privateFile(t, dir, "telnyx.env", field+"different-account-key\n")
	if run(dir, options{budget: "2.5", createGroup: true}, script(t)) == nil {
		t.Fatal("replayed a pending mutation under another credential")
	}
}

func TestInterruptedKeyInstallationResumesWithoutAnotherCreate(t *testing.T) {
	dir := setup(t)
	post := step{method: "POST", path: base + "/token_keys", fail: true}
	if run(dir, options{budget: "2.5"}, script(t, get("/token_groups", list(group)), get("/token_keys", list()), post)) == nil {
		t.Fatal("expected timeout")
	}
	// Simulate power loss after the one-time response was flushed and before
	// its key ID was committed to the local receipt.
	privateFile(t, dir, ".gateway-issued-"+keyID+".env", field+scoped+"\n")
	steps := script(t, get("/token_groups/"+groupID, data(group)), get("/token_keys", list(key)), discovery())
	if err := run(dir, options{budget: "2.5"}, steps); err != nil {
		t.Fatal(err)
	}
	if privateContents(t, dir, "gateway.env") != field+scoped+"\n" {
		t.Fatal("original secret was not recovered")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatal("private staging files remained after recovery")
	}
}

func TestInvalidKeyCapOrOwnerDoesNotStageReturnedToken(t *testing.T) {
	for name, mutation := range map[string][2]string{
		"cap": {"2.5", "1000"}, "duration": {"30d", "1d"}, "user": {`"token_user_id":null`, `"token_user_id":"person"`},
		"group": {groupID, "22222222-2222-4222-8222-222222222222"}, "models": {"GLM-5.3", "other"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := setup(t)
			issued := strings.TrimSuffix(strings.Replace(key, mutation[0], mutation[1], 1), "}") + `,"token":"ltg_sk_test-ONLY_123"}`
			steps := script(t, get("/token_groups", list(group)), get("/token_keys", list()), step{method: "POST", path: base + "/token_keys", response: data(issued), status: 201})
			if run(dir, options{budget: "2.5"}, steps) == nil {
				t.Fatal("accepted conflicting service-key policy")
			}
			if _, err := os.Lstat(filepath.Join(dir, "gateway.env")); !os.IsNotExist(err) {
				t.Fatal("staged a conflicting service key")
			}
		})
	}
}

func TestUnsupportedBudgetsAndConflictingCommandsHaveNoEffects(t *testing.T) {
	dir := setup(t)
	for _, options := range []options{{}, {budget: "0"}, {budget: "1000.000001"}, {budget: "1.0000001"}, {budget: "-1"}, {budget: "1e1"}, {createGroup: true}, {stageFrom: "unread", check: true}, {budget: "2.5", check: true}, {budget: "2.5", stageFrom: "unread"}} {
		if run(dir, options, script(t)) == nil {
			t.Fatal("invalid invocation accepted")
		}
	}
}

func TestTransientExitCodesAndExpiredDefinitiveRejection(t *testing.T) {
	for _, code := range []int{401, 403, 429, 503} {
		s := get("/token_groups", `{"error":"serving_unavailable"}`)
		s.status = code
		e := run(setup(t), options{budget: "20"}, script(t, s))
		if (exitCode(e) == 75) != (code == 429 || code == 503) {
			t.Fatalf("incorrect retry classification for HTTP %d", code)
		}
	}
	dir := setup(t)
	outage := get("/token_groups", `{"error":"serving_unavailable"}`)
	outage.status = 503
	var prior string
	post := step{method: "POST", path: base + "/token_groups", response: outage.response, status: 503, inspect: func(r *http.Request) { prior = r.Header.Get("Idempotency-Key") }}
	if e := run(dir, options{budget: "2.5", createGroup: true}, script(t, outage, post)); exitCode(e) != 75 {
		t.Fatal("503 was not retryable")
	}
	var state map[string]any
	if err := json.Unmarshal([]byte(privateContents(t, dir, "gateway-state.json")), &state); err != nil {
		t.Fatal(err)
	}
	state["pending"].(map[string]any)["started"] = time.Now().Add(-25 * time.Hour).UTC().Format(time.RFC3339)
	b, _ := json.Marshal(state)
	privateFile(t, dir, "gateway-state.json", string(b))
	if e := run(dir, options{budget: "2.5", createGroup: true}, script(t, outage)); e == nil {
		t.Fatal("renewed without inventory")
	}
	post.status, post.response = 201, data(group)
	post.inspect = func(r *http.Request) {
		if id := r.Header.Get("Idempotency-Key"); id == "" || id == prior {
			t.Fatal("expired operation did not get a fresh ID after reconciliation")
		}
	}
	if e := run(dir, options{budget: "2.5", createGroup: true}, script(t, get("/token_groups", list()), post)); e != nil {
		t.Fatal(e)
	}
}

type truncatedResponse struct{}

func (truncatedResponse) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (truncatedResponse) Close() error             { return nil }

func TestInterruptedHTTPBodyIsRetryable(t *testing.T) {
	transport := transportFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: truncatedResponse{}}, nil
	})
	if e := run(setup(t), options{budget: "20"}, transport); exitCode(e) != 75 {
		t.Fatal("response transport failure did not defer setup")
	}
}

func TestExplicitLegacyOutcomeKeepsOriginalUUIDAndAmbiguousTimeoutStaysAmbiguous(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprint(legacy), func(t *testing.T) {
			dir := setup(t)
			var id string
			post := step{method: "POST", path: base + "/token_groups", fail: true, inspect: func(r *http.Request) {
				if id != "" && id != r.Header.Get("Idempotency-Key") {
					t.Fatal("UUID changed before expiration")
				}
				id = r.Header.Get("Idempotency-Key")
			}}
			if e := run(dir, options{budget: "20"}, script(t, get("/token_groups", list()), post)); exitCode(e) != 75 {
				t.Fatal("expected uncertain timeout")
			}
			var s map[string]any
			if err := json.Unmarshal([]byte(privateContents(t, dir, "gateway-state.json")), &s); err != nil {
				t.Fatal(err)
			}
			op := s["pending"].(map[string]any)
			if legacy {
				delete(op, "outcome")
				b, _ := json.Marshal(s)
				privateFile(t, dir, "gateway-state.json", string(b))
				if e := run(dir, options{budget: "20", confirmPrior503: true}, script(t)); e != nil {
					t.Fatal(e)
				}
			} else if e := run(dir, options{budget: "20", confirmPrior503: true}, script(t)); e == nil {
				t.Fatal("a known uncertain operation was overwritten")
			}
			post.fail = false
			post.status = 503
			post.response = `{"error":"serving_unavailable"}`
			if e := run(dir, options{budget: "20"}, script(t, get("/token_groups", list()), post)); exitCode(e) != 75 {
				t.Fatal("expected 503")
			}
			if err := json.Unmarshal([]byte(privateContents(t, dir, "gateway-state.json")), &s); err != nil {
				t.Fatal(err)
			}
			op = s["pending"].(map[string]any)
			if (op["outcome"] == "serving_unavailable") != legacy || op["idempotency_key"] != id {
				t.Fatal("retry lost its original uncertainty or identity")
			}
		})
	}
}
