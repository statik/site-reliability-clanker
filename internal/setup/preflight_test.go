package setup

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/setup/awstest"
)

// roomy gives an account room for the run: free addresses, quotas, and none of the names.
func roomy(account *awstest.Account) *awstest.Account {
	account.Subnets = []awstest.Subnet{
		{ID: "subnet-a", VPC: "vpc-1", Zone: "zone-a", Free: 120},
		{ID: "subnet-b", VPC: "vpc-1", Zone: "zone-b", Free: 90}}
	account.Quotas = map[string]float64{"L-53DA6B97": 50, "L-69A177A2": 50, "L-1194D53C": 50,
		"L-3032A538": 50, "L-E79EC296": 50}
	account.LoadBalancers = []awstest.LoadBalancer{{Name: "a", Type: "application"},
		{Name: "b", Type: "application"}, {Name: "n", Type: "network"}}
	account.EKSClusters = []string{"one", "two", "three"}
	account.SecurityGroups = nil
	for index := range 40 {
		account.SecurityGroups = append(account.SecurityGroups, awstest.SecurityGroup{
			ID: fmt.Sprintf("sg-%04d", index), VPC: "vpc-1"})
	}
	account.Zones = []awstest.Zone{{ID: "ZLIVE", Name: "example.org.",
		NameServers: []string{"ns-1.example.net"}}}
	return account
}

func preflightFor(t *testing.T, state string) Preflight {
	t.Helper()
	account := AWS{Profile: "p", Region: "eu-west-1", Env: "prod-1", SDK: NewSDK(&fakeClients{})}
	found, err := account.preflight(context.Background(), preflightInput{env: "prod-1",
		account: "111122223333", subnets: []string{"subnet-a", "subnet-b"}, zoneID: "ZLIVE",
		zoneName: "example.org", state: state})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestPreflightCountsTheAddressesTheQuotasAndTheNames(t *testing.T) {
	account := awstest.Start(t, roomy(&awstest.Account{}))
	found := preflightFor(t, filepath.Join(t.TempDir(), "home.tfstate"))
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
	for _, call := range account.Calls() {
		_, operation, _ := strings.Cut(call.Operation, " ")
		reads := []string{"Describe", "List", "Get", "Head"}
		if !slices.ContainsFunc(reads, func(verb string) bool {
			return strings.HasPrefix(operation, verb)
		}) {
			t.Errorf("the preflight made a call that is not a read: %s", call.Operation)
		}
	}
}

func TestPreflightBlocksASmallSubnetAFullQuotaAndATakenName(t *testing.T) {
	account := roomy(&awstest.Account{})
	account.Subnets[0].Free, account.Subnets[1].Free = 20, 12
	account.EKSClusters = nil
	for index := range 50 {
		account.EKSClusters = append(account.EKSClusters, fmt.Sprintf("cluster-%d", index))
	}
	account.Roles = []awstest.Role{{Name: "clanker-prod-1-core"},
		{Name: "clanker-prod-1-planner", Tags: map[string]string{"clanker_env": "prod-1"}},
		{Name: "other"}}
	account.Zones[0].Records = []string{"example.org.", "src-prod-1.example.org."}
	account.Buckets = []awstest.Bucket{{Name: "clanker-prod-1-state-111122223333",
		Foreign: true}}
	awstest.Start(t, account)
	found := preflightFor(t, filepath.Join(t.TempDir(), "home.tfstate"))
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
	account := roomy(&awstest.Account{})
	account.Zones[0].Records = []string{"src-prod-1.example.org."}
	tags := map[string]string{"clanker_env": "prod-1"}
	// The state bucket is in another region of the account, the evidence bucket has no tags.
	account.Buckets = []awstest.Bucket{
		{Name: "clanker-prod-1-state-111122223333", Region: "us-east-2", Tags: tags},
		{Name: "clanker-prod-1-evidence-111122223333", Region: "eu-west-1"}}
	stand := awstest.Start(t, account)
	state := filepath.Join(t.TempDir(), "home.tfstate")
	content := `{"version":4,"resources":[{"mode":"data","type":"aws_vpc","instances":[]},
		{"mode":"managed","type":"aws_route53_record","name":"alias",
		 "instances":[{"attributes":{"fqdn":"src-prod-1.example.org."}}]}]}`
	if err := os.WriteFile(state, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	found := preflightFor(t, state)
	if !strings.Contains(found.Skipped, "exists") || len(found.Quotas) != 0 ||
		len(found.Subnets) != 0 {
		t.Fatalf("preflight = %+v", found)
	}
	if stand.Called("ec2 DescribeSubnets") || stand.Called("servicequotas GetServiceQuota") {
		t.Error("the preflight counted the addresses or the quotas again")
	}
	if found.Names[0].State != nameOurs || found.Names[3].State != nameOurs ||
		found.Names[4].State != nameTaken {
		t.Errorf("names = %+v, want the record and the bucket of another region as this "+
			"environment's, and the bucket without tags as taken", found.Names)
	}
	tagged := stand.Calls("s3 GetBucketTagging")
	if len(tagged) != 2 || tagged[0].Region != "us-east-2" || tagged[1].Region != "eu-west-1" {
		t.Errorf("the tags of the buckets were read in %+v, want the region of each bucket",
			tagged)
	}
	if err := os.WriteFile(state, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	session := AWS{Profile: "p", Region: "eu-west-1", SDK: NewSDK(&fakeClients{})}
	if _, err := session.preflight(context.Background(), preflightInput{state: state}); err == nil {
		t.Error("a state that is not JSON passed")
	}
}

func TestPreflightTakesTheDefaultOfAQuotaWithoutAValueOfTheAccount(t *testing.T) {
	account := roomy(&awstest.Account{})
	delete(account.Quotas, "L-3032A538")
	account.DefaultQuotas = map[string]float64{"L-3032A538": 6}
	stand := awstest.Start(t, account)
	found := preflightFor(t, filepath.Join(t.TempDir(), "home.tfstate"))
	if found.Quotas[3].Code != "L-3032A538" || found.Quotas[3].Limit != 6 {
		t.Errorf("quotas = %+v", found.Quotas)
	}
	stand.Fail("servicequotas GetAWSDefaultServiceQuota", awstest.Error{Status: 403,
		Code: "AccessDeniedException", Message: "denied"})
	stand.Update(func(a *awstest.Account) { a.Quotas = nil })
	session := AWS{Profile: "p", Region: "eu-west-1", SDK: NewSDK(&fakeClients{})}
	_, err := session.preflight(context.Background(), preflightInput{env: "prod-1",
		subnets: []string{"subnet-a"}, state: filepath.Join(t.TempDir(), "x")})
	if err == nil || !strings.Contains(err.Error(), "read the quota L-53DA6B97") {
		t.Errorf("err = %v, want the quota that could not be read", err)
	}
}

func TestAReviewWhoseSignInEndedAsksForANewOne(t *testing.T) {
	server, handler, _ := placedServer(t)
	body := `{"zone_id":"ZLIVE","tags":{},"checkout":"` + repoRoot(t) + `"}`
	if code, answer := post(t, server, handler, "/api/aws/details", body); code != http.StatusOK {
		t.Fatalf("details: status = %d, body = %v", code, answer)
	}
	account := awstest.Start(t, roomy(surveyAccount()))
	account.Fail("ec2 DescribeSubnets", awstest.Error{Code: "ExpiredToken",
		Message: "The security token included in the request is expired"})
	code, answer := post(t, server, handler, "/api/review", "")
	message, _ := answer["error"].(string)
	if code != http.StatusConflict || !strings.Contains(message, ErrNeedsLogin.Error()) {
		t.Fatalf("review: status = %d, error = %q, want 409 and a new sign-in", code, message)
	}
}

// reviewedServer is a wizard with the names and tags chosen, after a review.
func reviewedServer(t *testing.T, change func(*awstest.Account)) (*Server, http.Handler) {
	t.Helper()
	server, handler, _ := placedServer(t)
	body := `{"zone_id":"ZLIVE","tags":{},"checkout":"` + repoRoot(t) + `"}`
	if code, answer := post(t, server, handler, "/api/aws/details", body); code != http.StatusOK {
		t.Fatalf("details: status = %d, body = %v", code, answer)
	}
	// The survey is done: the calls of the preflight get the answers of an account with room.
	account := roomy(surveyAccount())
	change(account)
	awstest.Start(t, account)
	if code, answer := post(t, server, handler, "/api/review", ""); code != http.StatusOK {
		t.Fatalf("review: status = %d, body = %v", code, answer)
	}
	return server, handler
}

func TestTheReviewShowsThePreflightAndCreateRefusesWhatDoesNotFit(t *testing.T) {
	server, handler := reviewedServer(t, func(account *awstest.Account) {
		account.Subnets[0].Free, account.Subnets[1].Free = 200, 9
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
	server, handler := reviewedServer(t, func(*awstest.Account) {})
	server.preflight = nil
	code, answer := post(t, server, handler, "/api/deploy", "")
	message, _ := answer["error"].(string)
	if code != http.StatusBadRequest || !strings.Contains(message, "review again") {
		t.Fatalf("status = %d, error = %q", code, message)
	}
}
