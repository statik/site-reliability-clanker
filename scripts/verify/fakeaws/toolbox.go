package main

import (
	"net/http"
	"regexp"
	"strings"
)

// DeniedID is the authorization ID of the denial of the check: layer 10-network of the
// fixture fails its plan with it when the layer variable denied_authorization_id names it.
const deniedID = "c0r1e2d3e4n5i6a7l8c9h0e1c"

// deniedDetails are the details of deniedID as GetRequestAuthorizationDetails of the IAM
// toolbox gives them: IAM allowed CreateRole and denied the TagRole that it checks for the
// tags of the new role.
const deniedDetails = `{
  "evaluations": [
    {"action": "iam:CreateRole", "evaluatedEffect": "ALLOW", "context": {},
     "resource": "arn:aws:iam::111122223333:role/clanker-workload/check/clanker-check-efs-csi",
     "matchedPolicies": [{"uri": "arn:aws:iam::111122223333:policy/clanker-check-boundary",
       "matchedStatements": [{"sid": "ServicesThatThePlatformUses", "evaluatedEffect": "ALLOW"}]}]},
    {"action": "iam:TagRole", "evaluatedEffect": "EXPLICIT_DENY", "context": {},
     "resource": "arn:aws:iam::111122223333:role/clanker-workload/check/clanker-check-efs-csi",
     "matchedPolicies": [{"uri": "arn:aws:iam::111122223333:policy/clanker-check-scope",
       "matchedStatements": [{"sid": "TheTagOfTheEnvironmentStaysOnRoles",
         "evaluatedEffect": "DENY"}]}]}
  ],
  "requestContext": {"aws:RequestTag/clanker_env": "check",
    "aws:ResourceTag/clanker_env": "check", "aws:TagKeys": "[clanker_env]",
    "aws:SourceIp": "198.51.100.77"},
  "policies": [
    {"type": "IDENTITY_BASED_POLICY", "inline": false,
     "uri": "arn:aws:iam::111122223333:policy/clanker-check-scope",
     "attachedTo": [{"arn": "arn:aws:iam::111122223333:role/clanker/clanker-check-applier-10-network"}]},
    {"type": "PERMISSIONS_BOUNDARY", "inline": false,
     "uri": "arn:aws:iam::111122223333:policy/clanker-check-boundary",
     "attachedTo": [{"arn": "arn:aws:iam::111122223333:role/clanker/clanker-check-applier-10-network"}]}
  ]
}`

// signedRegion is the region in the signature of a request of an AWS SDK.
var signedRegion = regexp.MustCompile(`Credential=[^/]+/[0-9]+/([a-z0-9-]+)/`)

// authorizationDetails answers GetRequestAuthorizationDetails of the IAM toolbox: the
// details of deniedID, and ResourceNotFoundException for each other ID.
func (s *server) authorizationDetails(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/authorization-details/")
	region := ""
	if match := signedRegion.FindStringSubmatch(r.Header.Get("Authorization")); match != nil {
		region = match[1]
	}
	s.record.add("iam-toolbox", "GetRequestAuthorizationDetails", r,
		map[string]any{"id": id, "region": region})
	w.Header().Set("Content-Type", "application/json")
	if id != deniedID {
		w.Header().Set("X-Amzn-ErrorType", "ResourceNotFoundException")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message": "no such authorization"}`))
		return
	}
	_, _ = w.Write([]byte(deniedDetails))
}
