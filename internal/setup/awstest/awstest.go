// Package awstest stands in for the AWS APIs that the setup wizard and the installer call
// through the AWS SDK, in their wire formats: the EC2 query protocol, the AWS query
// protocol and AWS JSON. A test starts an Account and the SDK reaches it through
// AWS_ENDPOINT_URL, so the test never reaches AWS. The browser walk of the wizard runs the
// account of Fixture as a program, scripts/verify/fakeaccount.
//
// An Account answers from its fields. A field of a resource with an empty Region is in every
// region. A list answers PageSize items at a time, so a caller that reads one page only
// misses items.
package awstest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
)

// DefaultID is the ID of an account that names none.
const DefaultID = "111122223333"

// Account is one AWS account as the AWS SDK sees it.
type Account struct {
	// ID is the ID of the account, DefaultID when empty.
	ID string
	// Regions are the enabled regions of the account.
	Regions        []string
	VPCs           []VPC
	Subnets        []Subnet
	RouteTables    []RouteTable
	Instances      []Instance
	Interfaces     []Interface
	SecurityGroups []SecurityGroup
	Services       []Service
	// Clusters are the ARNs of the ECS clusters. A cluster of a service is one too.
	Clusters        []string
	TaskDefinitions []TaskDefinition
	Roles           []Role
	// Decisions are the answers of the IAM policy simulator by action. An action that it
	// does not name is allowed.
	Decisions map[string]string
	// RequiredTags are the tag keys that a launch must give its instance and its volume. A
	// dry run without one is refused with the encoded message EncodedRefusal.
	RequiredTags   []string
	EncodedRefusal string
	// NoDefaultVPC refuses a launch that names no subnet: the region has no default network.
	NoDefaultVPC bool
	// Parameters are the parameters of Parameter Store by name.
	Parameters map[string]string
	// Quotas are the service quotas that apply to the account by code, and DefaultQuotas
	// the defaults of AWS. A code without a value of its own has none.
	Quotas        map[string]float64
	DefaultQuotas map[string]float64
	LoadBalancers []LoadBalancer
	// EKSClusters are the names that ListClusters gives. EKSEndpoints are the clusters that
	// DescribeCluster knows; it refuses another name with ResourceNotFoundException.
	EKSClusters  []string
	EKSEndpoints []EKSEndpoint
	// Maximums are the maximums of the data points of a CloudWatch metric by its name.
	Maximums          map[string][]float64
	Zones             []Zone
	Buckets           []Bucket
	InferenceProfiles []InferenceProfile
	Groups            []Group
	// TargetGroups are the targets of each target group by its ARN.
	TargetGroups map[string][]Target
	// TargetGroupList are the target groups that DescribeTargetGroups lists.
	TargetGroupList []TargetGroup
	// Consoles are the console outputs of the instances by their IDs.
	Consoles map[string]string
	// RegistryToken is the password of the registry of the account for the user AWS.
	RegistryToken string
	// Repositories are the images of the ECR repositories by name. With AllRepositories a
	// repository that it does not name exists without images.
	Repositories    map[string][]RepositoryImage
	AllRepositories bool
	// ClusterStatus is the status of an ECS cluster by its ARN, ACTIVE when it has none.
	ClusterStatus map[string]string
	Tasks         []Task
	Policies      []Policy
	// InstanceProfiles, LogGroups and Aliases are names of IAM, CloudWatch Logs and KMS.
	InstanceProfiles []string
	LogGroups        []string
	Aliases          []string
	// Keys are the states of the KMS keys by their ARNs.
	Keys map[string]string
	// TagPolicy is the content of the effective tag policy of the account, or "" when no
	// tag policy applies. NoOrganization says that the account is in no organization.
	TagPolicy      string
	NoOrganization bool
	// Tagged are the tags of the resources that the tagging API finds, by their ARNs.
	Tagged    map[string]map[string]string
	Images    []Image
	Snapshots []Snapshot
	// DBInstances are the RDS DB instances and DBSnapshots their snapshots. An instance that
	// a snapshot restores gets the endpoint RestoredAddress and RestoredPort.
	DBInstances     []DBInstance
	DBSnapshots     []DBSnapshot
	RestoredAddress string
	RestoredPort    int
	// PageSize is the number of items of a page of a list, 2 when it is 0.
	PageSize int
	// Log gets one line for each call, when it is set.
	Log io.Writer
	// OnCall runs before each call is answered. An error that it returns is the answer. It
	// runs while the account is locked: it may change the fields of the account, and must not
	// call its methods.
	OnCall func(Call) error

	mu       sync.Mutex
	calls    []Call
	failures []failure
	// snapshotsMade counts the snapshots of RDS that the account created.
	snapshotsMade int
}

// Call is one call that the account answered.
type Call struct {
	// Operation is the signing name of the service and the operation, such as
	// "ec2 DescribeVpcs".
	Operation string
	Region    string
	// Key is the access key ID that signed the call.
	Key string
	// Params are the parameters of the call. A list of the query protocols has one name for
	// each item, such as SubnetId.1; a list of AWS JSON has its items under its name.
	Params url.Values
}

// Error is an answer of AWS that refuses a call.
type Error struct {
	// Status is the HTTP status, 400 when it is 0.
	Status  int
	Code    string
	Message string
	// Header holds headers of the answer, such as the region of a bucket of S3.
	Header map[string]string
	// head says that the answer is to HEAD, so it has no body.
	head bool
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func (e *Error) status() int {
	if e.Status == 0 {
		return http.StatusBadRequest
	}
	return e.Status
}

// failure fails the calls of an operation, once or always.
type failure struct {
	operation string
	err       *Error
	once      bool
}

// Start serves the account on a loopback address for the time of the test, and points
// the AWS SDK of the test at it: AWS_ENDPOINT_URL names it, and no variable names another
// endpoint for a service of the account.
func Start(t testing.TB, a *Account) *Account {
	t.Helper()
	server := httptest.NewServer(a)
	t.Cleanup(server.Close)
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "AWS_ENDPOINT_URL_") && served(name) {
			t.Setenv(name, "")
			os.Unsetenv(name)
		}
	}
	t.Setenv("AWS_ENDPOINT_URL", server.URL)
	return a
}

// served reports whether an endpoint variable names a service that the account answers.
// The sign-in services and the IAM toolbox have stand-ins of their own.
func served(name string) bool {
	for _, other := range []string{"STS", "SSO", "SSO_OIDC", "IAM_TOOLBOX"} {
		if name == "AWS_ENDPOINT_URL_"+other {
			return false
		}
	}
	return true
}

// Update changes the fields of the account while it serves.
func (a *Account) Update(change func(*Account)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	change(a)
}

// Fail makes each call of an operation fail with err.
func (a *Account) Fail(operation string, err Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.failures = append(a.failures, failure{operation: operation, err: &err})
}

// FailOnce makes the next call of an operation fail with err.
func (a *Account) FailOnce(operation string, err Error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.failures = append(a.failures, failure{operation: operation, err: &err, once: true})
}

// Calls returns the calls that the account answered, of the operations named, or all.
func (a *Account) Calls(operations ...string) []Call {
	a.mu.Lock()
	defer a.mu.Unlock()
	calls := []Call{}
	for _, call := range a.calls {
		if len(operations) == 0 || slices.Contains(operations, call.Operation) {
			calls = append(calls, call)
		}
	}
	return calls
}

// Called reports whether the account answered a call of the operation.
func (a *Account) Called(operation string) bool { return len(a.Calls(operation)) > 0 }

func (a *Account) accountID() string {
	if a.ID == "" {
		return DefaultID
	}
	return a.ID
}

func (a *Account) pageSize() int {
	if a.PageSize <= 0 {
		return 2
	}
	return a.PageSize
}

// signature is the credential scope of a request that SigV4 signed.
var signature = regexp.MustCompile(`Credential=([A-Z0-9]+)/[0-9]+/([a-z0-9-]+)/([a-z0-9-]+)/`)

// ServeHTTP answers one call of the AWS SDK.
func (a *Account) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	found := signature.FindStringSubmatch(r.Header.Get("Authorization"))
	if found == nil {
		writePlain(w, http.StatusForbidden, "the stand-in answers signed requests only")
		return
	}
	key, region, service := found[1], found[2], found[3]
	proto, known := protocols[service]
	if !known {
		writePlain(w, http.StatusNotFound, "the stand-in does not serve "+service)
		return
	}
	req, err := proto.read(service, r)
	if err != nil {
		writePlain(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Region, req.Key = region, key
	out, err := a.answer(req)
	if err != nil {
		refusal := *toError(err)
		refusal.head = req.head
		proto.writeError(w, &refusal)
		return
	}
	proto.write(w, out)
}

// answer records a call and answers it from the account.
func (a *Account) answer(req *request) (any, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	call := Call{Operation: req.Operation, Region: req.Region, Key: req.Key,
		Params: req.Params}
	a.calls = append(a.calls, call)
	if a.Log != nil {
		fmt.Fprintln(a.Log, logLine(call))
	}
	if err := a.failed(call); err != nil {
		return nil, err
	}
	handle, known := handlers[req.Operation]
	if !known {
		return nil, &Error{Code: "InvalidAction", Message: "the stand-in has no answer for " +
			req.Operation}
	}
	return handle(a, req)
}

// failed returns the failure of a call, if one is set.
func (a *Account) failed(call Call) error {
	for index, failing := range a.failures {
		if failing.operation != call.Operation {
			continue
		}
		if failing.once {
			a.failures = slices.Delete(a.failures, index, index+1)
		}
		return failing.err
	}
	if a.OnCall != nil {
		return a.OnCall(call)
	}
	return nil
}

// logLine is a call as the log shows it: the operation, the region, the kind of the key
// (AKIA for long-term keys, ASIA for a session) and the parameters, sorted.
func logLine(call Call) string {
	kind := call.Key
	if len(kind) > 4 {
		kind = kind[:4]
	}
	return fmt.Sprintf("%s region=%s key=%s %s", call.Operation, call.Region, kind,
		call.Params.Encode())
}

// toError returns the Error of an answer. Another error is a fault of the stand-in.
func toError(err error) *Error {
	var refusal *Error
	if errors.As(err, &refusal) {
		return refusal
	}
	return &Error{Status: http.StatusInternalServerError, Code: "InternalFailure",
		Message: err.Error()}
}

func writePlain(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(status)
	fmt.Fprintln(w, text)
}

// request is a call that a protocol read.
type request struct {
	Operation, Region, Key string
	Params                 url.Values
	// body is the JSON body of a call of AWS JSON.
	body map[string]any
	// head says that the call is HEAD, whose answer has no body.
	head bool
}

// handler answers one operation. Its answer is what the protocol of the service writes.
type handler func(a *Account, req *request) (any, error)

// handlers are the operations that the account answers, by Call.Operation.
var handlers = map[string]handler{}

// register adds the handlers of a service.
func register(service string, operations map[string]handler) {
	for name, handle := range operations {
		handlers[service+" "+name] = handle
	}
}

// str returns a string of the JSON body of a call.
func (r *request) str(name string) string {
	value, _ := r.body[name].(string)
	return value
}

// strs returns a list of strings of the JSON body of a call.
func (r *request) strs(name string) []string {
	items, _ := r.body[name].([]any)
	values := []string{}
	for _, item := range items {
		if text, ok := item.(string); ok {
			values = append(values, text)
		}
	}
	return values
}

// flatten gives the parameters of a JSON body: each string under its name, each list of
// strings as items under its name, and anything else as JSON.
func flatten(body map[string]any) url.Values {
	params := url.Values{}
	for name, value := range body {
		switch typed := value.(type) {
		case string:
			params.Add(name, typed)
		case []any:
			for _, item := range typed {
				if text, ok := item.(string); ok {
					params.Add(name, text)
					continue
				}
				data, _ := json.Marshal(item)
				params.Add(name, string(data))
			}
		default:
			text, _ := json.Marshal(typed)
			params.Add(name, string(text))
		}
	}
	return params
}
