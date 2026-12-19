package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"homelab/ufi-router/internal/telnyxkey"
)

const (
	deviceDir   = "/etc/zeroclaw"
	envField    = "ZEROCLAW_providers__models__custom__telnyx__api_key="
	modelName   = "GLM-5.3"
	groupName   = "ufi-zeroclaw"
	serviceName = "ufi-zeroclaw-service"
	stageFile   = "gateway.env"
	stageHelp   = "restore the original owner-only backup using its saved service-key ID and SHA-256. For a pre-existing key without that binding, review and revoke it in Telnyx, then confirm its absence from the group's inventory before starting fresh"
)

var (
	amountPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,3})(\.[0-9]{1,6})?$`)
	idPattern     = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	scopedPattern = regexp.MustCompile(`^ltg_sk_[A-Za-z0-9_-]{1,505}$`)
	errSecret     = errors.New("the one-time service-key secret is unavailable. Use -stage-from to " + stageHelp)
)

type options struct {
	budget, stageFrom                   string
	check, createGroup, confirmPrior503 bool
}

func main() {
	var opts options
	flag.StringVar(&opts.budget, "budget-usd", "", "USD cap per 30 days on both group and service key (positive, up to 1000, at most six decimal places)")
	flag.BoolVar(&opts.createGroup, "create-group", false, "ensure only the group, allowing an idempotent group POST if listing returns HTTP 503")
	flag.BoolVar(&opts.confirmPrior503, "confirm-prior-503", false, "record operator confirmation that every earlier POST for a legacy group receipt returned serving_unavailable")
	flag.StringVar(&opts.stageFrom, "stage-from", "", stageHelp)
	flag.BoolVar(&opts.check, "check", false, "check the staged key with the gateway models endpoint")
	flag.Parse()
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	if os.Geteuid() != 0 {
		fmt.Fprintln(os.Stderr, "Run this command as root on the dongle.")
		os.Exit(1)
	}
	if err := run(deviceDir, opts, nil); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(exitCode(err))
	}
	switch {
	case opts.confirmPrior503:
		fmt.Println("Recorded the confirmed group-create rejection in the private receipt.")
	case opts.createGroup:
		fmt.Println("Telnyx confirmed the ufi-zeroclaw group, GLM-5.3 allowlist and requested 30-day cap.")
	case opts.budget != "":
		fmt.Println("Telnyx confirmed the group-owned service key and both 30-day caps. The staged key lists only GLM-5.3 with chat tools.")
	case opts.stageFrom != "":
		fmt.Println("The staged credential matches the saved service-key receipt. Discovery confirmed GLM-5.3 with chat tools. Use -budget-usd to verify the current group and key caps.")
	default:
		fmt.Println("The staged key lists only GLM-5.3 with chat tools. This discovery checks model access only.")
	}
}

// Key budgets are USD amounts above zero and at most 1000. Keep the exact
// decimal when serializing a retry of the operator's request.
func parseBudget(s string) (json.Number, error) {
	if amountPattern.MatchString(s) {
		n, _ := new(big.Rat).SetString(s)
		if n.Sign() > 0 && n.Cmp(big.NewRat(1000, 1)) <= 0 {
			if strings.Contains(s, ".") {
				s = strings.TrimSuffix(strings.TrimRight(s, "0"), ".")
			}
			return json.Number(s), nil
		}
	}
	return "", errors.New("supply a positive -budget-usd up to 1000 with at most six decimal places")
}

type provisioning struct {
	dir     *os.File
	http    *http.Client
	account string
	state   receipt
	budget  json.Number
}

func run(path string, opts options, transport http.RoundTripper) error {
	modes := 0
	for _, selected := range []bool{opts.check, opts.stageFrom != "", opts.budget != ""} {
		if selected {
			modes++
		}
	}
	if modes != 1 || ((opts.createGroup || opts.confirmPrior503) && opts.budget == "") || (opts.confirmPrior503 && opts.createGroup) {
		return errors.New("use -check, -stage-from FILE, or -budget-usd AMOUNT (optionally with -create-group)")
	}
	var budget json.Number
	var err error
	if opts.budget != "" {
		if budget, err = parseBudget(opts.budget); err != nil {
			return err
		}
	}
	dir, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return errors.New("cannot open the ZeroClaw credential directory")
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0022 != 0 {
		return errors.New("the credential directory must be owned by the operator and writable only by its owner")
	}
	if syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return errBusy
	}
	p := provisioning{dir: dir, budget: budget, http: &http.Client{Transport: transport, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	staged, err := existingToken(filepath.Join(path, stageFile))
	if err != nil {
		return err
	}
	if opts.check {
		if staged == "" {
			return errors.New("no scoped gateway key is staged")
		}
		return discover(p.http, staged)
	}
	if err = p.load(); err != nil {
		return err
	}
	if opts.stageFrom != "" {
		if p.state.KeyID == "" {
			return errSecret
		}
		token := telnyxkey.Read(opts.stageFrom)
		if !scopedPattern.MatchString(token) {
			return errors.New("the supplied private assignment must contain a scoped gateway key")
		}
		if p.state.KeyHash != tokenHash(token) || (staged != "" && staged != token) {
			return errors.New("the backup must match the saved service-key hash and any existing staged credential")
		}
		if err = discover(p.http, token); err != nil {
			return err
		}
		if staged != "" {
			return nil
		}
		return p.writeFile(stageFile, []byte(envField+token+"\n"), false)
	}
	if staged != "" && (p.state.KeyID == "" || p.state.KeyHash != tokenHash(staged)) {
		return errors.New("the staged key has no matching management receipt. Use -check for model discovery")
	}
	p.account = telnyxkey.Read(filepath.Join(path, "telnyx.env"))
	if p.account == "" || strings.HasPrefix(p.account, "ltg_sk_") {
		return errors.New("the private Telnyx account credential is unavailable")
	}
	if op := p.state.Pending; op != nil {
		if time.Now().Before(op.Started) {
			return errClock
		}
		accountHash := tokenHash(p.account)
		if op.AccountHash != "" && op.AccountHash != accountHash {
			return errors.New("the management credential changed while a create was pending. Review the account inventory")
		}
		// Preserve a pending operation written before credential binding was added.
		if op.AccountHash == "" {
			op.AccountHash = accountHash
			if err = p.save(); err != nil {
				return err
			}
		}
	}
	if opts.confirmPrior503 {
		op := p.state.Pending
		body, _ := json.Marshal(p.groupPayload())
		if op == nil || op.Route != "token_groups" || (op.Outcome != "" && op.Outcome != "serving_unavailable") || string(op.Body) != string(body) {
			return errors.New("confirmation applies only to the original budget and a legacy pending group POST with known 503 responses")
		}
		op.Outcome = "serving_unavailable"
		return p.save()
	}
	if err = p.ensureGroup(opts.createGroup); err != nil {
		return err
	}
	if opts.createGroup {
		return nil
	}
	token, err := p.ensureServiceKey(staged)
	if err != nil {
		return err
	}
	if err = discover(p.http, token); err != nil {
		return fmt.Errorf("the scoped key is staged. %w", err)
	}
	return nil
}

type resource struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Allowed   []string        `json:"allowed_models"`
	MaxBudget json.Number     `json:"max_budget"`
	Period    string          `json:"budget_duration"`
	Group     string          `json:"token_group_id"`
	User      json.RawMessage `json:"token_user_id"`
	Token     string          `json:"token"`
	Blocked   bool            `json:"blocked"`
}

func (r resource) policy(budget json.Number) bool {
	want, _ := new(big.Rat).SetString(budget.String())
	got, ok := new(big.Rat).SetString(r.MaxBudget.String())
	return ok && got.Cmp(want) == 0 && r.Period == "30d" && !r.Blocked && idPattern.MatchString(r.ID)
}

func (p *provisioning) groupPayload() map[string]any {
	return map[string]any{"name": groupName, "allowed_models": []string{modelName}, "max_budget": p.budget, "budget_duration": "30d"}
}

func (p *provisioning) ensureGroup(groupOnly bool) error {
	const route = "token_groups"
	var r *resource
	var err error
	unlisted := false
	if p.state.GroupID != "" && !p.state.Unlisted {
		r, err = p.readID(route, p.state.GroupID)
	} else {
		r, err = p.named(route, groupName, "")
		var outage *httpFailure
		if groupOnly && p.state.GroupID == "" && errors.As(err, &outage) && outage.status == 503 && outage.listPage == 1 {
			unlisted, err = true, nil
		}
		if err == nil && r == nil {
			if p.state.GroupID != "" {
				return errors.New("the previously confirmed group is absent from the inventory")
			}
			r, err = p.create(route, p.groupPayload(), !unlisted)
		}
	}
	if err != nil {
		return err
	}
	if r.Name != groupName || !r.policy(p.budget) || !slices.Equal(r.Allowed, []string{modelName}) || (p.state.GroupID != "" && p.state.GroupID != r.ID) {
		return errors.New("the named group conflicts with the requested model, 30-day cap, status or saved identity")
	}
	if p.state.GroupID == r.ID && p.state.Unlisted == unlisted {
		return nil
	}
	p.state.GroupID, p.state.Unlisted, p.state.Pending = r.ID, unlisted, nil
	return p.save()
}

func tokenHash(token string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(token))) }

func (p *provisioning) ensureServiceKey(staged string) (string, error) {
	const route = "token_keys"
	var r *resource
	var err error
	if p.state.KeyID != "" {
		r, err = p.readID(route, p.state.KeyID)
	} else {
		r, err = p.named(route, serviceName, p.state.GroupID)
		if err == nil && r == nil {
			payload := map[string]any{"name": serviceName, "token_group_id": p.state.GroupID, "token_user_id": nil, "allowed_models": []string{modelName}, "max_budget": p.budget, "budget_duration": "30d"}
			r, err = p.create(route, payload, true)
		}
	}
	if err != nil {
		return "", err
	}
	if !r.policy(p.budget) || r.Name != serviceName || r.Group != p.state.GroupID || string(r.User) != "null" || (r.Allowed != nil && !slices.Equal(r.Allowed, []string{modelName})) || (p.state.KeyID != "" && p.state.KeyID != r.ID) {
		return "", errors.New("the service key conflicts with the requested group ownership, 30-day cap, model or status")
	}
	return p.stageIssued(r, staged)
}
