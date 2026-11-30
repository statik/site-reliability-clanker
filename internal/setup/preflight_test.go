package setup

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// roomyCLI answers the calls of the preflight for an account with room for the run.
func roomyCLI() *fakeCLI {
	return &fakeCLI{answers: map[string]string{
		"ec2 describe-subnets": `[{"id":"subnet-a","zone":"zone-a","free":120},
			{"id":"subnet-b","zone":"zone-b","free":90}]`,
		"service-quotas get-service-quota":  `50`,
		"elbv2 describe-load-balancers":     `["application","application","network"]`,
		"eks list-clusters":                 `3`,
		"ec2 describe-security-groups":      `40`,
		"cloudwatch get-metric-statistics":  `null`,
		"route53 list-resource-record-sets": `[]`,
		"iam list-roles":                    `[]`,
	}, errors: map[string]error{
		"s3api head-bucket": &CLIError{Command: "aws s3api", Err: errors.New("exit status 254"),
			Stderr: "An error occurred (404) when calling the HeadBucket operation: Not Found"},
	}}
}

func preflightFor(t *testing.T, cli *fakeCLI, state string) Preflight {
	t.Helper()
	account := AWS{Profile: "p", Region: "eu-west-1", Env: "prod-1", Run: cli.run}
	found, err := account.preflight(context.Background(), preflightInput{env: "prod-1",
		account: "111122223333", subnets: []string{"subnet-a", "subnet-b"}, zoneID: "ZLIVE",
		zoneName: "example.org", state: state})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestPreflightCountsTheAddressesTheQuotasAndTheNames(t *testing.T) {
	cli := roomyCLI()
	found := preflightFor(t, cli, filepath.Join(t.TempDir(), "home.tfstate"))
	if len(found.Blocked) != 0 {
		t.Fatalf("blocked: %q", found.Blocked)
	}
	if found.NeedEach != 16 || found.NeedTotal != 2*16+44 || found.FreeTotal != 210 {
		t.Errorf("need %d each and %d in all, free %d", found.NeedEach, found.NeedTotal,
			found.FreeTotal)
	}
	used := map[string]float64{}
	for _, quota := range found.Quotas {
		used[quota.Code] = quota.Used
		if quota.Limit != 50 {
			t.Errorf("%s: limit %g", quota.Code, quota.Limit)
		}
	}
	want := map[string]float64{"L-53DA6B97": 2, "L-69A177A2": 1, "L-1194D53C": 3,
		"L-3032A538": 0, "L-E79EC296": 40}
	for code, count := range want {
		if used[code] != count {
			t.Errorf("%s: used %g, want %g", code, used[code], count)
		}
	}
	names := []string{}
	for _, name := range found.Names {
		names = append(names, name.Name+"="+name.State)
	}
	for _, name := range []string{"src-prod-1.example.org=free", "src-prod-1-idp.example.org=free",
		"15 names that start with clanker-prod-1-=free",
		"clanker-prod-1-state-111122223333=free", "clanker-prod-1-evidence-111122223333=free"} {
		if !slices.Contains(names, name) {
			t.Errorf("the names lack %s: %q", name, names)
		}
	}
	for _, call := range cli.calls {
		verb, _, _ := strings.Cut(call[1], "-")
		if !slices.Contains([]string{"describe", "list", "get", "head"}, verb) {
			t.Errorf("the preflight made a call that is not a read: %q", call)
		}
	}
}

func TestPreflightBlocksASmallSubnetAFullQuotaAndATakenName(t *testing.T) {
	cli := roomyCLI()
	cli.answers["ec2 describe-subnets"] = `[{"id":"subnet-a","zone":"zone-a","free":20},
		{"id":"subnet-b","zone":"zone-b","free":12}]`
	cli.answers["eks list-clusters"] = `50`
	cli.answers["iam list-roles"] = `["clanker-prod-1-core","clanker-prod-1-planner"]`
	cli.answers["route53 list-resource-record-sets"] = `["src-prod-1.example.org."]`
	cli.onCall = func(args []string) {
		if args[1] == "list-role-tags" {
			cli.answers["iam list-role-tags"] = `null`
			if args[3] == "clanker-prod-1-planner" {
				cli.answers["iam list-role-tags"] = `"prod-1"`
			}
		}
	}
	cli.errors["s3api head-bucket"] = &CLIError{Command: "aws s3api",
		Err: errors.New("exit status 254"), Stderr: "An error occurred (403) when calling " +
			"the HeadBucket operation: Forbidden"}
	found := preflightFor(t, cli, filepath.Join(t.TempDir(), "home.tfstate"))
	for _, want := range []string{
		"the subnet subnet-b has 12 free addresses, and each chosen subnet needs 16",
		"the chosen subnets have 32 free addresses together, and the run needs 76",
		"the quota EKS clusters (L-1194D53C) is 50 and 50 are in use, and the run needs 1 more",
		"the DNS name src-prod-1.example.org exists in the zone, and the home stack of " +
			"prod-1 did not create it",
		"the IAM role clanker-prod-1-core exists and does not carry the tag clanker_env=prod-1",
		"the S3 bucket clanker-prod-1-state-111122223333 exists in another account",
	} {
		if !slices.ContainsFunc(found.Blocked, func(reason string) bool {
			return strings.HasPrefix(reason, want)
		}) {
			t.Errorf("the preflight does not block for %q: %q", want, found.Blocked)
		}
	}
	if slices.ContainsFunc(found.Blocked, func(reason string) bool {
		return strings.Contains(reason, "subnet-a") || strings.Contains(reason, "planner")
	}) {
		t.Errorf("the preflight blocks for a subnet with room or a role of its own: %q",
			found.Blocked)
	}
}

func TestPreflightAfterTheFirstApplyChecksOnlyTheNames(t *testing.T) {
	cli := roomyCLI()
	cli.answers["route53 list-resource-record-sets"] = `["src-prod-1.example.org."]`
	cli.answers["s3api get-bucket-tagging"] = `"prod-1"`
	delete(cli.errors, "s3api head-bucket")
	state := filepath.Join(t.TempDir(), "home.tfstate")
	content := `{"version":4,"resources":[{"mode":"data","type":"aws_vpc","instances":[]},
		{"mode":"managed","type":"aws_route53_record","name":"alias",
		 "instances":[{"attributes":{"fqdn":"src-prod-1.example.org."}}]}]}`
	if err := os.WriteFile(state, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	found := preflightFor(t, cli, state)
	if len(found.Blocked) != 0 || !strings.Contains(found.Skipped, "exists") ||
		len(found.Quotas) != 0 || len(found.Subnets) != 0 {
		t.Fatalf("preflight = %+v", found)
	}
	if cli.called("ec2 describe-subnets") || cli.called("service-quotas get-service-quota") {
		t.Error("the preflight counted the addresses or the quotas again")
	}
	if found.Names[0].State != nameOurs || found.Names[3].State != nameOurs {
		t.Errorf("names = %+v, want the record and the bucket as this environment's",
			found.Names)
	}
	if err := os.WriteFile(state, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	account := AWS{Profile: "p", Region: "eu-west-1", Run: cli.run}
	if _, err := account.preflight(context.Background(), preflightInput{state: state}); err == nil {
		t.Error("a state that is not JSON passed")
	}
}

func TestPreflightTakesTheDefaultOfAQuotaWithoutAValueOfTheAccount(t *testing.T) {
	cli := roomyCLI()
	cli.errors["service-quotas get-service-quota"] = &CLIError{Command: "aws service-quotas",
		Err: errors.New("exit status 254"), Stderr: "An error occurred " +
			"(NoSuchResourceException) when calling the GetServiceQuota operation"}
	cli.answers["service-quotas get-aws-default-service-quota"] = `6`
	found := preflightFor(t, cli, filepath.Join(t.TempDir(), "home.tfstate"))
	if found.Quotas[3].Code != "L-3032A538" || found.Quotas[3].Limit != 6 {
		t.Errorf("quotas = %+v", found.Quotas)
	}
	cli.errors["service-quotas get-aws-default-service-quota"] = errors.New("denied")
	account := AWS{Profile: "p", Region: "eu-west-1", Run: cli.run}
	_, err := account.preflight(context.Background(), preflightInput{env: "prod-1",
		subnets: []string{"subnet-a"}, state: filepath.Join(t.TempDir(), "x")})
	if err == nil || !strings.Contains(err.Error(), "read the quota L-53DA6B97") {
		t.Errorf("err = %v, want the quota that could not be read", err)
	}
}

// reviewedServer is a wizard with the names and tags chosen, after a review.
func reviewedServer(t *testing.T, change func(cli *fakeCLI)) (*Server, http.Handler) {
	t.Helper()
	server, handler, cli := placedServer(t)
	body := `{"zone_id":"ZLIVE","tags":{},"checkout":"` + repoRoot(t) + `"}`
	if code, answer := post(t, server, handler, "/api/aws/details", body); code != http.StatusOK {
		t.Fatalf("details: status = %d, body = %v", code, answer)
	}
	// The survey is done: the calls of the preflight get the answers of an account with room.
	room := roomyCLI()
	for key, answer := range room.answers {
		cli.answers[key] = answer
	}
	if cli.errors == nil {
		cli.errors = map[string]error{}
	}
	cli.errors["s3api head-bucket"] = room.errors["s3api head-bucket"]
	change(cli)
	if code, answer := post(t, server, handler, "/api/review", ""); code != http.StatusOK {
		t.Fatalf("review: status = %d, body = %v", code, answer)
	}
	return server, handler
}

func TestTheReviewShowsThePreflightAndCreateRefusesWhatDoesNotFit(t *testing.T) {
	server, handler := reviewedServer(t, func(cli *fakeCLI) {
		cli.answers["ec2 describe-subnets"] = `[{"id":"subnet-a","zone":"zone-a","free":200},
			{"id":"subnet-b","zone":"zone-b","free":9}]`
	})
	_, state := request(t, handler, server.Token(), http.MethodGet, "/api/state", "")
	preflight, _ := state["preflight"].(map[string]any)
	if preflight == nil || preflight["need_each"] != float64(16) {
		t.Fatalf("the state has no preflight: %v", state["preflight"])
	}
	code, answer := post(t, server, handler, "/api/deploy", "")
	message, _ := answer["error"].(string)
	if code != http.StatusBadRequest || !strings.Contains(message, "the subnet subnet-b has 9 "+
		"free addresses") {
		t.Fatalf("status = %d, error = %q", code, message)
	}
	if server.job != nil {
		t.Fatal("the installer started")
	}
}

func TestCreateNeedsAReviewThatCheckedTheAccount(t *testing.T) {
	server, handler := reviewedServer(t, func(*fakeCLI) {})
	server.preflight = nil
	code, answer := post(t, server, handler, "/api/deploy", "")
	message, _ := answer["error"].(string)
	if code != http.StatusBadRequest || !strings.Contains(message, "review again") {
		t.Fatalf("status = %d, error = %q", code, message)
	}
}
