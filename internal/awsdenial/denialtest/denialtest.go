// Package denialtest stands in for the IAM toolbox and for DecodeAuthorizationMessage of STS
// in tests, in the wire format of the AWS SDK. A test that uses it never reaches AWS.
package denialtest

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/iamtoolbox"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/statik/site-reliability-clanker/internal/awsdenial"
)

// The fixtures of the stand-in. TagRoleID names the details of a refusal of iam:TagRole,
// when IAM checked the tags of a new role: the response of AWS to a real refusal, with the
// names of the account replaced. ChecksID names details with the checks of each
// evaluation: an explicit deny of a service control policy and an implicit deny of a
// permissions boundary.
const (
	TagRoleID = "a0b1c2d3e4f5g6h7i8j9k0l1m"
	ChecksID  = "n2o3p4q5r6s7t8u9v0w1x2y3z"
	// TagRoleError is the error of OpenTofu for the refusal of TagRoleID.
	TagRoleError = "Error: creating IAM Role (clanker-test-env-efs-csi): operation error " +
		"IAM: CreateRole, https response error StatusCode: 403, RequestID: " +
		"00000000-0000-0000-0000-000000000000, api error AccessDenied: User: " +
		"arn:aws:sts::000000000000:assumed-role/clanker-test-env-applier-20-cluster/" +
		"WI-0001-G-000000000001 is not authorized to perform: iam:TagRole on resource: " +
		"arn:aws:iam::000000000000:role/clanker-workload/test-env/clanker-test-env-efs-csi " +
		"with an explicit deny in an identity-based policy: " +
		"arn:aws:iam::000000000000:policy/clanker-test-env-scope. Go to " +
		"https://us-east-1.console.aws.amazon.com/iam/home?region=us-east-1" +
		"#/authorization-details/" + TagRoleID + " for complete details, or call the " +
		"GetRequestAuthorizationDetails API with the following authorization id: " + TagRoleID
	// Encoded is an encoded authorization failure message that the stand-in decodes into
	// a refusal of ec2:RunInstances by a statement whose condition names a tag.
	Encoded = "ENCODED-FIXTURE-MESSAGE-0123456789"
	// EncodedError is the error of EC2 with Encoded.
	EncodedError = "api error UnauthorizedOperation: You are not authorized to perform this " +
		"operation. Encoded authorization failure message: " + Encoded
	// DecodedMessage is the message that the stand-in gives for Encoded.
	DecodedMessage = `{"allowed":false,"explicitDeny":true,"matchedStatements":{"items":[` +
		`{"statementId":"DenyLaunchWithoutOwner","effect":"DENY","conditions":{"items":[` +
		`{"key":"aws:RequestTag/example:owner","values":{"items":[{"value":"true"}]}}]}}]},` +
		`"context":{"action":"ec2:RunInstances","resource":"arn:aws:ec2:us-west-2:` +
		`000000000000:instance/*","conditions":{"items":[{"key":"aws:SourceIp","values":` +
		`{"items":[{"value":"192.0.2.10"}]}},{"key":"aws:RequestTag/team","values":` +
		`{"items":[{"value":"platform"}]}}]}}}`
)

// Server answers GetRequestAuthorizationDetails and DecodeAuthorizationMessage.
type Server struct {
	URL string

	mu sync.Mutex
	// Details maps an authorization ID to the JSON of its details, and "<ID>#<token>" to
	// the page of the token nextToken. An ID that it lacks is not found.
	Details map[string]string
	// Pending is the number of calls for details that answer ResourceNotFound before the
	// details, as when AWS has not recorded them yet.
	Pending int
	// Denied makes each call answer AccessDenied.
	Denied bool
	// Decoded maps an encoded message to its decoded text.
	Decoded map[string]string
	// Calls records each call: "details <id> <region>" or "decode <region>".
	Calls []string
}

// New starts the stand-in with the fixtures.
func New(t *testing.T) *Server {
	t.Helper()
	s := &Server{Details: map[string]string{TagRoleID: fixture(t, "tagrole.json"),
		ChecksID: fixture(t, "checks.json")}, Decoded: map[string]string{Encoded: DecodedMessage}}
	server := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(server.Close)
	s.URL = server.URL
	return s
}

// fixture reads a file of the testdata directory of package awsdenial.
func fixture(t *testing.T, name string) string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	data, err := os.ReadFile(filepath.Join(filepath.Dir(file), "..", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Change changes the stand-in under its lock.
func (s *Server) Change(change func(s *Server)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(s)
}

// Recorded returns the calls so far.
func (s *Server) Recorded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.Calls...)
}

// Decoder returns a decoder whose clients call the stand-in, with no pause between tries.
func (s *Server) Decoder() awsdenial.Decoder {
	keys := credentials.NewStaticCredentialsProvider("AKIAFIXTUREDENIAL001", "fixture", "")
	return awsdenial.Decoder{Caller: "the fixture role", Pause: 1,
		Toolbox: func(region string) awsdenial.ToolboxAPI {
			return iamtoolbox.New(iamtoolbox.Options{Region: region,
				BaseEndpoint: aws.String(s.URL), Credentials: keys})
		},
		STS: func(region string) awsdenial.STSAPI {
			return sts.New(sts.Options{Region: region, BaseEndpoint: aws.String(s.URL),
				Credentials: keys})
		}}
}

// signedRegion is the region in the signature of a request.
var signedRegion = regexp.MustCompile(`Credential=[^/]+/[0-9]+/([a-z0-9-]+)/`)

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	region := ""
	if match := signedRegion.FindStringSubmatch(r.Header.Get("Authorization")); match != nil {
		region = match[1]
	}
	if id, found := strings.CutPrefix(r.URL.Path, "/authorization-details/"); found {
		s.Calls = append(s.Calls, "details "+id+" "+region)
		if next := r.URL.Query().Get("nextToken"); next != "" {
			id += "#" + next
		}
		s.details(w, id)
		return
	}
	body, _ := io.ReadAll(r.Body)
	form, _ := url.ParseQuery(string(body))
	if r.Method != http.MethodPost || form.Get("Action") != "DecodeAuthorizationMessage" {
		http.NotFound(w, r)
		return
	}
	s.Calls = append(s.Calls, "decode "+region)
	s.decode(w, form.Get("EncodedMessage"))
}

func (s *Server) details(w http.ResponseWriter, id string) {
	if s.Denied {
		failure(w, http.StatusForbidden, "AccessDeniedException")
		return
	}
	body, found := s.Details[id]
	if s.Pending > 0 || !found {
		s.Pending--
		failure(w, http.StatusNotFound, "ResourceNotFoundException")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, body)
}

func failure(w http.ResponseWriter, status int, kind string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Amzn-ErrorType", kind)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"__type": kind, "message": kind})
}

// decode answers DecodeAuthorizationMessage in the XML of STS.
func (s *Server) decode(w http.ResponseWriter, encoded string) {
	w.Header().Set("Content-Type", "text/xml")
	decoded, found := s.Decoded[encoded]
	if s.Denied || !found {
		code := "InvalidAuthorizationMessageException"
		if s.Denied {
			code = "AccessDenied"
		}
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, "<ErrorResponse><Error><Type>Sender</Type><Code>%s</Code>"+
			"<Message>%s</Message></Error><RequestId>fixture</RequestId></ErrorResponse>",
			code, code)
		return
	}
	var escaped strings.Builder
	_ = xml.EscapeText(&escaped, []byte(decoded))
	fmt.Fprintf(w, "<DecodeAuthorizationMessageResponse><DecodeAuthorizationMessageResult>"+
		"<DecodedMessage>%s</DecodedMessage></DecodeAuthorizationMessageResult>"+
		"<ResponseMetadata><RequestId>fixture</RequestId></ResponseMetadata>"+
		"</DecodeAuthorizationMessageResponse>", escaped.String())
}
