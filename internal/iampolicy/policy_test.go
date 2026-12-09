package iampolicy

import (
	"strings"
	"testing"
)

func TestParsePolicyReadsStringsAndLists(t *testing.T) {
	policy, err := ParsePolicy("p", `{"Version":"2012-10-17","Statement":{"Effect":"Deny",
		"NotAction":"s3:Get*","NotResource":["a","b"],
		"Condition":{"Bool":{"aws:SecureTransport":false},"StringEquals":{"k":["x","y"]}}}}`)
	if err != nil {
		t.Fatal(err)
	}
	statement := policy.Statements[0]
	if statement.label(0) != "statement 0" || len(statement.NotResource) != 2 {
		t.Fatalf("statement %+v", statement)
	}
	if len(statement.Conditions) != 2 || statement.Conditions[0].Operator != "Bool" ||
		statement.Conditions[0].Values[0] != "false" {
		t.Fatalf("conditions %+v", statement.Conditions)
	}
}

func TestParsePolicyRefusesWhatItCannotJudge(t *testing.T) {
	cases := map[string]string{
		"policy variable": `{"Statement":[{"Effect":"Allow","Action":"s3:*",` +
			`"Resource":"arn:aws:s3:::b/${aws:username}/*"}]}`,
		"principal": `{"Statement":[{"Effect":"Allow","Principal":"*","Action":"s3:*",` +
			`"Resource":"*"}]}`,
		"no statement": `{"Version":"2012-10-17","Statement":[]}`,
		"no Statement": `{"Version":"2012-10-17"}`,
		"bad effect":   `{"Statement":[{"Effect":"Maybe","Action":"*","Resource":"*"}]}`,
		"action and not": `{"Statement":[{"Effect":"Allow","Action":"*","NotAction":"a",` +
			`"Resource":"*"}]}`,
		"no resource": `{"Statement":[{"Effect":"Allow","Action":"*"}]}`,
		"not json":    `{"Statement":`,
		"bad condition type": `{"Statement":[{"Effect":"Allow","Action":"*","Resource":"*",` +
			`"Condition":{"Bool":{"k":{"a":1}}}}]}`,
	}
	for name, text := range cases {
		if _, err := ParsePolicy("named-policy", text); err == nil {
			t.Errorf("%s: the policy must be refused", name)
		} else if !strings.Contains(err.Error(), "named-policy") {
			t.Errorf("%s: the error must name the policy: %v", name, err)
		}
	}
}
