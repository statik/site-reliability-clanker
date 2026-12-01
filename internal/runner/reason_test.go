package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/statik/site-reliability-clanker/internal/awsdenial/denialtest"
)

// progress returns n lines of progress of an apply, as OpenTofu prints them.
func progress(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "module.cluster.aws_eks_access_policy_association.this[\"%03d\"]: "+
			"Creation complete after 1s [id=clanker-test-env#arn:aws:iam::000000000000:"+
			"role/r%03d]\n", i, i)
	}
	return b.String()
}

// nodeGroupError is one diagnostic of OpenTofu, as it prints it with -no-color.
const nodeGroupError = `Error: creating EKS Node Group (clanker-test-env:default): ` +
	`operation error EKS: CreateNodegroup, https response error StatusCode: 400, RequestID: ` +
	`00000000-0000-0000-0000-000000000000, InvalidParameterException: The subnets are not in ` +
	`the network of the cluster

  with module.cluster.aws_eks_node_group.default,
  on modules/cluster/main.tf line 80, in resource "aws_eks_node_group" "default":
  80: resource "aws_eks_node_group" "default" {`

const addonError = `Error: waiting for EKS Add-On (clanker-test-env:coredns) create: timeout ` +
	`while waiting for state to become 'ACTIVE'

  with module.cluster.aws_eks_addon.coredns,
  on modules/cluster/main.tf line 120, in resource "aws_eks_addon" "coredns":
 120: resource "aws_eks_addon" "coredns" {`

// encodedPrefix is the start of the error of EC2 for a refusal with an encoded message.
const encodedPrefix = "Error: creating EC2 Instance: operation error EC2: RunInstances, " +
	"https response error StatusCode: 403, RequestID: 00000000-0000-0000-0000-000000000000, " +
	"api error UnauthorizedOperation: You are not authorized to perform this operation. " +
	"Encoded authorization failure message: "

// details returns n lines of 99 bytes of the detail of a diagnostic.
func details(n int) []string {
	lines := []string{}
	for i := range n {
		lines = append(lines, fmt.Sprintf("  line %02d of the detail of the diagnostic%s", i,
			strings.Repeat(".", 58)))
	}
	return lines
}

// coloredError is a diagnostic as tofu prints it without -no-color.
const coloredError = "\x1b[31m╷\x1b[0m\x1b[0m\n" +
	"\x1b[31m│\x1b[0m \x1b[0m\x1b[1m\x1b[31mError: \x1b[0m\x1b[0m\x1b[1mReference to " +
	"undeclared input variable\x1b[0m\n" +
	"\x1b[31m│\x1b[0m \x1b[0m\n" +
	"\x1b[31m│\x1b[0m \x1b[0m\x1b[0m  on main.tf line 2, in resource \"terraform_data\" \"a\":\n" +
	"\x1b[31m│\x1b[0m \x1b[0m   2:   input = \x1b[4mvar.missing\x1b[0m\x1b[0m\n" +
	"\x1b[31m│\x1b[0m \x1b[0m\n" +
	"\x1b[31m╵\x1b[0m\x1b[0m\n"

func TestFailureReason(t *testing.T) {
	progressLines := strings.Split(strings.TrimSpace(progress(100)), "\n")
	longDetail := details(30)
	cases := []struct {
		name, output, want string
	}{
		{"no output", "", ""},
		{"short output without a diagnostic", progress(3), strings.TrimSpace(progress(3))},
		{"one diagnostic after many progress lines", progress(200) + "\n" + nodeGroupError + "\n",
			nodeGroupError},
		{"two diagnostics", progress(200) + "\n" + nodeGroupError + "\n\n" + addonError + "\n",
			nodeGroupError + "\n\n" + addonError},
		{"diagnostics longer than the limit",
			progress(50) + "\n" + nodeGroupError + "\n\nError: Invalid value for input variable\n\n" +
				strings.Join(longDetail, "\n") + "\n",
			nodeGroupError + "\n\nError: Invalid value for input variable\n\n" +
				strings.Join(longDetail[:9], "\n") + "\n… 21 more lines in the job log"},
		{"a diagnostic line longer than the limit",
			progress(5) + encodedPrefix + strings.Repeat("Ab0-", 500) + "\n\n" +
				"  with aws_instance.test,\n  on main.tf line 1, in resource \"aws_instance\":\n",
			strings.TrimSpace(encodedPrefix) + " …\n… 3 more lines in the job log"},
		{"a colored diagnostic in its frame", progress(3) + coloredError,
			"│ Error: Reference to undeclared input variable\n│ \n" +
				"│   on main.tf line 2, in resource \"terraform_data\" \"a\":\n" +
				"│    2:   input = var.missing\n│ \n╵"},
		{"no diagnostic and longer than the limit", progress(100),
			strings.Join(progressLines[90:], "\n")},
		{"one line longer than the limit", strings.Repeat("0123456789", 300),
			"… 456789" + strings.Repeat("0123456789", 149)},
		{"one line of characters of three bytes", strings.Repeat("│", 1000),
			"… " + strings.Repeat("│", 498)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := failureReason(tc.output)
			if got != tc.want {
				t.Errorf("reason\n%s\nwant\n%s", got, tc.want)
			}
			if len(got) > maxReason || !utf8.ValidString(got) {
				t.Errorf("the reason has %d bytes, valid UTF-8 %t; want at most %d valid bytes",
					len(got), utf8.ValidString(got), maxReason)
			}
		})
	}
}

// failingTofu prints the file $FAKE_TOFU_PRINT and fails.
const failingTofu = `#!/bin/sh
cat "$FAKE_TOFU_PRINT" >&2
exit 1
`

// failTofu runs `tofu apply` with failingTofu, which prints output.
func failTofu(t *testing.T, output string) error {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "tofu"), []byte(failingTofu), 0o755); err != nil {
		t.Fatal(err)
	}
	printed := filepath.Join(t.TempDir(), "printed")
	if err := os.WriteFile(printed, []byte(output), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_TOFU_PRINT", printed)
	p := run{job: Job{Env: "test-env", Layer: "20-cluster"}, stack: t.TempDir()}
	return newRunner(t).tofu(context.Background(), p, nil, nil, "apply")
}

func TestAFailedTofuCommandGivesItsDiagnosticsAsTheReason(t *testing.T) {
	err := failTofu(t, progress(200)+"\n"+nodeGroupError+"\n")
	want := "tofu apply for test-env/20-cluster: exit status 1: " + nodeGroupError
	if err == nil || err.Error() != want {
		t.Errorf("error %v, want %s", err, want)
	}
}

func TestAFailedTofuCommandWithoutOutputGivesNoEmptyReason(t *testing.T) {
	err := failTofu(t, "")
	if want := "tofu apply for test-env/20-cluster: exit status 1"; err == nil ||
		err.Error() != want {
		t.Errorf("error %v, want %s", err, want)
	}
}

// The reason leaves out the stale plan after diagnostics that fill the limit, and the check
// still finds it.
func TestAStalePlanIsFoundInTheWholeOutput(t *testing.T) {
	err := failTofu(t, "Error: Invalid value for input variable\n\n"+
		strings.Join(details(30), "\n")+"\n\nError: Saved plan is stale\n\nThe given plan "+
		"file can no longer be applied because the state was changed by another operation "+
		"after the plan was created.\n")
	if !errors.Is(err, ErrStalePlan) {
		t.Errorf("error %v, want ErrStalePlan", err)
	}
}

// The decoder of access denials reads the reason that a failed apply gives.
func TestTheDenialDecoderExplainsTheReasonOfARefusal(t *testing.T) {
	s := denialtest.New(t)
	reason := failureReason(progress(200) + "\n" + denialtest.TagRoleError + "\n\n" +
		"  with module.cluster.aws_iam_role.efs_csi,\n")
	blocks := s.Decoder().Explain(context.Background(), reason)
	if len(blocks) != 1 || !strings.Contains(blocks[0], "explicit deny: iam:TagRole") {
		t.Errorf("reasons %q, want the explicit deny of iam:TagRole", blocks)
	}
	want := []string{"details " + denialtest.TagRoleID + " us-east-1"}
	if got := s.Recorded(); !reflect.DeepEqual(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
}

// A reason that is cut in an encoded message adds no part of it to the text that the
// decoder reads: the log and the error of the job.
func TestAReasonCutInAnEncodedMessageAddsNoPartOfIt(t *testing.T) {
	s := denialtest.New(t)
	encoded := strings.Repeat("Ab0-", 500)
	s.Change(func(s *denialtest.Server) {
		s.Decoded = map[string]string{encoded: denialtest.DecodedMessage}
	})
	output := progress(5) + encodedPrefix + encoded + "\n\n  with aws_instance.test,\n"
	decoder := s.Decoder()
	decoder.Region = "eu-west-1"
	blocks := decoder.Explain(context.Background(), output+"\n"+failureReason(output))
	if len(blocks) != 1 || !strings.Contains(blocks[0], "explicit deny: ec2:RunInstances") {
		t.Errorf("reasons %q, want the explicit deny of ec2:RunInstances", blocks)
	}
	if got, want := s.Recorded(), []string{"decode eu-west-1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
}
