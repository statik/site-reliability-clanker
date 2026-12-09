package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// ApprovalsPath is the path of the approval settings in the runbooks repository.
const ApprovalsPath = "policy/approvals.json"

const approvalsFormat = `the file must be {"t3_approvers": N} or {"t3_approvers": N, ` +
	`"mcp_approve_tiers": [...]}. The allowed values of N are 1 and 2. The list names the ` +
	`tiers, of T0 to T3, that a person may approve through MCP`

// Tiers are the names of the risk tiers, from the lowest to the highest.
var Tiers = []string{"T0", "T1", "T2", "T3"}

// defaultMCPTiers are the tiers that a person may approve through MCP when the settings
// file does not name them. runbooks/policy/tier.rego has the same default.
var defaultMCPTiers = []string{"T1", "T2", "T3"}

// Approvals are the approval settings of the runbooks repository. The zero value is the
// settings of a repository that has no settings file: tier T3 needs two approvers, and a
// person may approve tiers T1, T2 and T3 through MCP.
type Approvals struct {
	// t3One is true when the file sets one approver for tier T3.
	t3One bool
	// mcpNamed is true when the file has mcp_approve_tiers. mcpTiers is then its list.
	mcpNamed bool
	mcpTiers []string
}

// approvalsFile is the content of a settings file, as the file writes it.
type approvalsFile struct {
	t3Approvers string
	mcpNamed    bool
	mcpTiers    []string
}

// ParseApprovals reads the content of the settings file. It accepts exactly one JSON object
// with the key t3_approvers, whose value is 1 or 2, and the optional key mcp_approve_tiers,
// a list of tier names with no name twice. Everything else is an error.
func ParseApprovals(source []byte) (Approvals, error) {
	file, err := readApprovalsFile(source)
	if err != nil {
		return Approvals{}, fmt.Errorf("%s is not valid (%w): %s", ApprovalsPath, err,
			approvalsFormat)
	}
	if err := checkMCPTiers(file.mcpTiers); err != nil {
		return Approvals{}, fmt.Errorf("%s has %w: %s", ApprovalsPath, err, approvalsFormat)
	}
	approvals := Approvals{mcpNamed: file.mcpNamed, mcpTiers: file.mcpTiers}
	switch file.t3Approvers {
	case "1":
		approvals.t3One = true
		return approvals, nil
	case "2":
		return approvals, nil
	default:
		return Approvals{}, fmt.Errorf("%s has t3_approvers = %s: %s", ApprovalsPath,
			file.t3Approvers, approvalsFormat)
	}
}

// checkMCPTiers refuses a name in mcp_approve_tiers that is not a tier, and a tier that
// the list names twice.
func checkMCPTiers(tiers []string) error {
	for i, tier := range tiers {
		if !slices.Contains(Tiers, tier) {
			return fmt.Errorf("the tier %q in mcp_approve_tiers, which is not one of %s", tier,
				strings.Join(Tiers, ", "))
		}
		if slices.Contains(tiers[:i], tier) {
			return fmt.Errorf("the tier %s twice in mcp_approve_tiers", tier)
		}
	}
	return nil
}

// ApprovalsFile returns the content of the settings file that sets the number of approvers
// of tier T3. The number is text, as a setting of the environment gives it, and must be 1
// or 2: the values that ParseApprovals accepts.
func ApprovalsFile(t3Approvers string) ([]byte, error) {
	if t3Approvers != "1" && t3Approvers != "2" {
		return nil, fmt.Errorf("the number of approvers of tier T3 is %q, and the allowed "+
			"values are 1 and 2", t3Approvers)
	}
	content := []byte(`{"t3_approvers": ` + t3Approvers + "}\n")
	if _, err := ParseApprovals(content); err != nil {
		return nil, err
	}
	return content, nil
}

// readApprovalsFile reads the settings file token by token, because the decoder of a
// struct ignores the case of a key and accepts a key that comes twice.
func readApprovalsFile(source []byte) (approvalsFile, error) {
	decoder := json.NewDecoder(bytes.NewReader(source))
	decoder.UseNumber()
	if err := expectDelim(decoder, '{'); err != nil {
		return approvalsFile{}, err
	}
	file, err := readApprovalsKeys(decoder)
	if err != nil {
		return approvalsFile{}, err
	}
	if err := expectDelim(decoder, '}'); err != nil {
		return approvalsFile{}, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return approvalsFile{}, notOneObject(err)
	}
	return file, nil
}

// expectDelim reads the next token, which must be the delimiter.
func expectDelim(decoder *json.Decoder, delim json.Delim) error {
	token, err := decoder.Token()
	if err != nil || token != delim {
		return notOneObject(err)
	}
	return nil
}

// readApprovalsKeys reads each key of the object of the settings file and its value. Each
// key comes once, and t3_approvers must be one of them.
func readApprovalsKeys(decoder *json.Decoder) (approvalsFile, error) {
	file := approvalsFile{}
	seen := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return approvalsFile{}, err
		}
		key, _ := token.(string)
		if seen[key] {
			return approvalsFile{}, fmt.Errorf("the key %s comes twice", key)
		}
		seen[key] = true
		if err := readApprovalsValue(decoder, key, &file); err != nil {
			return approvalsFile{}, err
		}
	}
	if !seen["t3_approvers"] {
		return approvalsFile{}, errors.New("it has no key t3_approvers")
	}
	return file, nil
}

// notOneObject says that the source is not one JSON object, or why the decoder stopped.
func notOneObject(err error) error {
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return err
	}
	return errors.New("it is not one JSON object")
}

// readApprovalsValue reads the value of one key of the settings file into file.
func readApprovalsValue(decoder *json.Decoder, key string, file *approvalsFile) error {
	switch key {
	case "t3_approvers":
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		number, ok := token.(json.Number)
		if !ok {
			return errors.New("the value of t3_approvers is not a number")
		}
		file.t3Approvers = number.String()
		return nil
	case "mcp_approve_tiers":
		tiers, err := readNames(decoder)
		if err != nil {
			return err
		}
		file.mcpNamed, file.mcpTiers = true, tiers
		return nil
	default:
		return fmt.Errorf("the key %q is not t3_approvers or mcp_approve_tiers", key)
	}
}

// readNames reads a JSON list of strings.
func readNames(decoder *json.Decoder) ([]string, error) {
	notList := errors.New("the value of mcp_approve_tiers is not a list of tier names")
	if token, err := decoder.Token(); err != nil || token != json.Delim('[') {
		return nil, notList
	}
	names := []string{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		name, ok := token.(string)
		if !ok {
			return nil, notList
		}
		names = append(names, name)
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim(']') {
		return nil, notList
	}
	return names, nil
}

// OnePersonAlone reports whether one person approves alone: the settings of a team of one,
// `{"t3_approvers": 1}`. The person who asked for a run of a runbook then counts among its
// approvers. Otherwise another person approves the run.
func (a Approvals) OnePersonAlone() bool { return a.t3One }

// MCPTiers returns the tiers that a person may approve through MCP, from the lowest to the
// highest. An empty list means that no approval is given through MCP.
func (a Approvals) MCPTiers() []string {
	named := defaultMCPTiers
	if a.mcpNamed {
		named = a.mcpTiers
	}
	tiers := []string{}
	for _, tier := range Tiers {
		if slices.Contains(named, tier) {
			tiers = append(tiers, tier)
		}
	}
	return tiers
}

// MCPApproves reports whether a person may approve a work item of the tier through MCP.
func (a Approvals) MCPApproves(tier string) bool {
	return slices.Contains(a.MCPTiers(), tier)
}

// RunApprovers is the number of distinct approvers that a run of a runbook that waits for a
// decision needs: the number of its tier, and at least one, because a person decides.
func (a Approvals) RunApprovers(tier string) int {
	return max(a.Required(tier), 1)
}

// Required is the number of distinct approvers that a change of the tier needs.
func (a Approvals) Required(tier string) int {
	switch tier {
	case "T3":
		if a.t3One {
			return 1
		}
		return 2
	case "T2":
		return 1
	default:
		return 0
	}
}
