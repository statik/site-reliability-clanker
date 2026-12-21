package setup

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// HomeVars are the inputs of the home stack that home.tfvars holds. The file can hold the
// required tags, the model key and a licence key, so no error and no log line has a value of it.
type HomeVars struct {
	Env     string
	Region  string
	Network string
	Subnets []string
	// RouterGroup is the security group of a router in the network, or "". AccessCIDRs are
	// the address ranges outside the network that the load balancer admits too.
	RouterGroup string
	AccessCIDRs []string
	ZoneID      string
	Tags        map[string]string
	ModelKey    string
	// BedrockModels is the inference profile of Amazon Bedrock for each role. It takes the
	// place of ModelKey.
	BedrockModels map[string]string
	// ConnectLicenseKey is the licence key of Posit Connect for the packs connect and
	// connect-vm. A person writes it into the file; empty writes no input.
	ConnectLicenseKey string
	InstanceType      string
	// Application is the name of the pack, whose images have a repository in the stack.
	Application string
	// T3Approvers is the number of people who must approve a change of tier T3: 1 or 2.
	// Zero writes no input, and the core keeps the number of its source files.
	T3Approvers int
	// DatabaseClass is the class of the database: db.t4g.micro for a test environment,
	// db.t4g.small for production. Empty writes no input, and the stack keeps db.t4g.micro.
	DatabaseClass string
	// BackupDays is the number of days of the automatic backups of the database, 7 to 35.
	// Zero writes no input, and the stack keeps 7.
	BackupDays int
	// MultiAZ adds a standby database in a second zone. False writes no input, and the
	// stack keeps one zone.
	MultiAZ bool
	// RunnerReleasesKept is the number of releases whose runner images stay in the runner
	// repository, 2 or more. Zero writes no input, and the stack keeps 5.
	RunnerReleasesKept int
}

// tfvarsValue is one value of a tfvars file: a string, a list of strings or a map of
// strings. A whole number and a bool are text too. The home stack has no other kind of
// input.
type tfvarsValue struct {
	text  *string
	list  []string
	table map[string]string
}

// homeVarNames maps the variables of home.tfvars to their kind: s a string or a whole
// number, l a list, m a map. The installer gives the realm and the two values of phase 2
// itself.
var homeVarNames = map[string]byte{
	"env_name": 's', "region": 's', "vpc_id": 's', "private_subnet_ids": 'l',
	"router_security_group_id": 's', "zone_id": 's', "required_tags": 'm',
	"model_api_key": 's', "core_instance_type": 's', "application_name": 's',
	"bedrock_models": 'm', "t3_approvers": 's', "access_cidrs": 'l',
	"database_instance_class": 's', "database_backup_days": 's', "database_multi_az": 's',
	"runner_releases_kept": 's', "connect_license_key": 's',
}

// ReadHomeVars reads home.tfvars. A file that does not exist gives no values.
func ReadHomeVars(path string) (HomeVars, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return HomeVars{}, false, nil
	}
	if err != nil {
		return HomeVars{}, false, fmt.Errorf("read %s: %w", path, err)
	}
	values, err := parseTfvars(string(data))
	if err != nil {
		return HomeVars{}, false, fmt.Errorf("read %s: %w", path, err)
	}
	vars := HomeVars{}
	for name, value := range values {
		kind, known := homeVarNames[name]
		if !known {
			return HomeVars{}, false, fmt.Errorf("read %s: the home stack has no input %s: "+
				"remove it from the file", path, name)
		}
		if err := vars.set(name, kind, value); err != nil {
			return HomeVars{}, false, fmt.Errorf("read %s: %w", path, err)
		}
	}
	return vars, true, nil
}

// plainSetters, checkedSetters, listSetters and tableSetters store the value of each variable
// of home.tfvars in its field of HomeVars. A checked setter can refuse a text that does not
// fit its variable.
var plainSetters = map[string]func(v *HomeVars, text string){
	"env_name":                 func(v *HomeVars, t string) { v.Env = t },
	"region":                   func(v *HomeVars, t string) { v.Region = t },
	"vpc_id":                   func(v *HomeVars, t string) { v.Network = t },
	"router_security_group_id": func(v *HomeVars, t string) { v.RouterGroup = t },
	"zone_id":                  func(v *HomeVars, t string) { v.ZoneID = t },
	"model_api_key":            func(v *HomeVars, t string) { v.ModelKey = t },
	"connect_license_key":      func(v *HomeVars, t string) { v.ConnectLicenseKey = t },
	"core_instance_type":       func(v *HomeVars, t string) { v.InstanceType = t },
	"application_name":         func(v *HomeVars, t string) { v.Application = t },
	"database_instance_class":  func(v *HomeVars, t string) { v.DatabaseClass = t },
}

var checkedSetters = map[string]func(v *HomeVars, text string) error{
	"t3_approvers":         (*HomeVars).setT3Approvers,
	"database_backup_days": (*HomeVars).setBackupDays,
	"database_multi_az":    (*HomeVars).setMultiAZ,
	"runner_releases_kept": (*HomeVars).setRunnerReleasesKept,
}

var listSetters = map[string]func(v *HomeVars, list []string){
	"private_subnet_ids": func(v *HomeVars, l []string) { v.Subnets = l },
	"access_cidrs":       func(v *HomeVars, l []string) { v.AccessCIDRs = l },
}

var tableSetters = map[string]func(v *HomeVars, table map[string]string){
	"required_tags":  func(v *HomeVars, t map[string]string) { v.Tags = t },
	"bedrock_models": func(v *HomeVars, t map[string]string) { v.BedrockModels = t },
}

// hasKind reports whether the value is of the kind that its variable needs.
func hasKind(kind byte, value tfvarsValue) bool {
	return !(value.text == nil && kind == 's' || value.list == nil && kind == 'l' ||
		value.table == nil && kind == 'm')
}

// set stores one value of home.tfvars. It refuses a value of the wrong kind or a text
// that does not fit its variable.
func (v *HomeVars) set(name string, kind byte, value tfvarsValue) error {
	if !hasKind(kind, value) {
		return fmt.Errorf("the input %s has a value of another kind", name)
	}
	if setPlain, ok := plainSetters[name]; ok {
		setPlain(v, *value.text)
	}
	if setChecked, ok := checkedSetters[name]; ok {
		return setChecked(v, *value.text)
	}
	if setList, ok := listSetters[name]; ok {
		setList(v, value.list)
	}
	if setTable, ok := tableSetters[name]; ok {
		setTable(v, value.table)
	}
	return nil
}

// setT3Approvers reads the input t3_approvers, which must be 1 or 2.
func (v *HomeVars) setT3Approvers(text string) error {
	number, err := strconv.Atoi(text)
	if err != nil || (number != 1 && number != 2) {
		return errors.New("the input t3_approvers must be 1 or 2, the number of people who " +
			"must approve a high-risk (T3) change")
	}
	v.T3Approvers = number
	return nil
}

// setBackupDays reads the input database_backup_days, which must be 7 to 35.
func (v *HomeVars) setBackupDays(text string) error {
	days, err := strconv.Atoi(text)
	if err != nil || CheckBackupDays(days) != nil {
		return errors.New("the input database_backup_days must be a whole number of days " +
			"from 7 to 35")
	}
	v.BackupDays = days
	return nil
}

// setMultiAZ reads the input database_multi_az, which must be true or false.
func (v *HomeVars) setMultiAZ(text string) error {
	on, err := strconv.ParseBool(text)
	if err != nil || (text != "true" && text != "false") {
		return errors.New("the input database_multi_az must be true or false")
	}
	v.MultiAZ = on
	return nil
}

// setRunnerReleasesKept reads the input runner_releases_kept, which must be 2 or more: the
// release that runs and the one before it.
func (v *HomeVars) setRunnerReleasesKept(text string) error {
	number, err := strconv.Atoi(text)
	if err != nil || number < 2 {
		return errors.New("the input runner_releases_kept must be a whole number of 2 or " +
			"more: the release that runs and the one before it stay for a rollback")
	}
	v.RunnerReleasesKept = number
	return nil
}

// WriteHomeVars writes home.tfvars, readable only by its owner.
func WriteHomeVars(path string, v HomeVars) error {
	var b strings.Builder
	b.WriteString("# Written by `clanker install --cloud aws`. It holds the inputs of the home " +
		"stack.\n# Keep it private: it can hold the required tags, the model key and " +
		"a licence key.\n\n")
	line := func(name, value string) { fmt.Fprintf(&b, "%s = %s\n", name, value) }
	line("env_name", hclString(v.Env))
	line("region", hclString(v.Region))
	line("vpc_id", hclString(v.Network))
	line("private_subnet_ids", hclList(v.Subnets))
	writeIf(&b, v.RouterGroup != "", "router_security_group_id", hclString(v.RouterGroup))
	writeIf(&b, len(v.AccessCIDRs) > 0, "access_cidrs", hclList(v.AccessCIDRs))
	line("zone_id", hclString(v.ZoneID))
	table(&b, "required_tags", v.Tags)
	writeIf(&b, v.InstanceType != "", "core_instance_type", hclString(v.InstanceType))
	writeIf(&b, v.Application != "", "application_name", hclString(v.Application))
	writeIf(&b, v.ModelKey != "", "model_api_key", hclString(v.ModelKey))
	writeIf(&b, v.ConnectLicenseKey != "", "connect_license_key",
		hclString(v.ConnectLicenseKey))
	if len(v.BedrockModels) > 0 {
		table(&b, "bedrock_models", v.BedrockModels)
	}
	writeIf(&b, v.T3Approvers != 0, "t3_approvers", strconv.Itoa(v.T3Approvers))
	writeIf(&b, v.DatabaseClass != "", "database_instance_class", hclString(v.DatabaseClass))
	writeIf(&b, v.BackupDays != 0, "database_backup_days", strconv.Itoa(v.BackupDays))
	writeIf(&b, v.MultiAZ, "database_multi_az", "true")
	writeIf(&b, v.RunnerReleasesKept != 0, "runner_releases_kept",
		strconv.Itoa(v.RunnerReleasesKept))
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	// WriteFile keeps the mode of a file that exists.
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("make %s readable only by you: %w", path, err)
	}
	return nil
}

// table writes a map of strings, sorted by key.
func table(b *strings.Builder, name string, values map[string]string) {
	b.WriteString(name + " = {\n")
	for _, key := range slices.Sorted(maps.Keys(values)) {
		fmt.Fprintf(b, "  %s = %s\n", hclString(key), hclString(values[key]))
	}
	b.WriteString("}\n")
}

// writeIf writes an optional input when it is set.
func writeIf(b *strings.Builder, set bool, name, value string) {
	if set {
		fmt.Fprintf(b, "%s = %s\n", name, value)
	}
}

// hclList writes a list of strings for HCL.
func hclList(values []string) string {
	quoted := make([]string, 0, len(values))
	for _, value := range values {
		quoted = append(quoted, hclString(value))
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// hclString quotes a string for HCL. HCL reads ${ and %{ as the start of a template.
func hclString(value string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`,
		"${", "$${", "%{", "%%{")
	return `"` + replacer.Replace(value) + `"`
}

// tfvarsParser reads the part of the HCL syntax that a tfvars file of the home stack uses:
// attributes whose value is a quoted string, a whole number, a bool, a list of strings or an
// object of strings, with comments. Its errors name the line and never a value.
type tfvarsParser struct {
	text string
	at   int
	line int
}

func parseTfvars(text string) (map[string]tfvarsValue, error) {
	p := &tfvarsParser{text: text, line: 1}
	values := map[string]tfvarsValue{}
	for {
		p.skip()
		if p.at >= len(p.text) {
			return values, nil
		}
		name, err := p.identifier()
		if err != nil {
			return nil, err
		}
		if _, seen := values[name]; seen {
			return nil, p.fail("the input %s is set twice", name)
		}
		p.skip()
		if !p.take('=') {
			return nil, p.fail("the input %s has no =", name)
		}
		value, err := p.value(name)
		if err != nil {
			return nil, err
		}
		values[name] = value
	}
}

func (p *tfvarsParser) fail(format string, args ...any) error {
	return fmt.Errorf("line %d: %s", p.line, fmt.Sprintf(format, args...))
}

// skip passes over spaces, line ends, commas and comments.
func (p *tfvarsParser) skip() {
	for p.at < len(p.text) {
		switch c := p.text[p.at]; {
		case c == '\n':
			p.line++
			p.at++
		case c == ' ' || c == '\t' || c == '\r' || c == ',':
			p.at++
		case c == '#' || strings.HasPrefix(p.text[p.at:], "//"):
			for p.at < len(p.text) && p.text[p.at] != '\n' {
				p.at++
			}
		case strings.HasPrefix(p.text[p.at:], "/*"):
			end := strings.Index(p.text[p.at+2:], "*/")
			if end < 0 {
				p.at = len(p.text)
				return
			}
			p.line += strings.Count(p.text[p.at:p.at+2+end], "\n")
			p.at += end + 4
		default:
			return
		}
	}
}

func (p *tfvarsParser) take(c byte) bool {
	if p.at < len(p.text) && p.text[p.at] == c {
		p.at++
		return true
	}
	return false
}

func (p *tfvarsParser) identifier() (string, error) {
	start := p.at
	for p.at < len(p.text) {
		r := rune(p.text[p.at])
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '-' {
			break
		}
		p.at++
	}
	if p.at == start {
		return "", p.fail("a name of an input is expected")
	}
	return p.text[start:p.at], nil
}

func (p *tfvarsParser) value(name string) (tfvarsValue, error) {
	p.skip()
	switch {
	case p.take('"'):
		text, err := p.rest(name)
		return tfvarsValue{text: &text}, err
	case p.take('['):
		list, err := p.list(name)
		return tfvarsValue{list: list}, err
	case p.take('{'):
		table, err := p.object(name)
		return tfvarsValue{table: table}, err
	case strings.HasPrefix(p.text[p.at:], "true") || strings.HasPrefix(p.text[p.at:], "false"):
		word := p.word()
		return tfvarsValue{text: &word}, nil
	case p.at < len(p.text) && isDigit(p.text[p.at]):
		number := p.number()
		return tfvarsValue{text: &number}, nil
	}
	return tfvarsValue{}, p.fail("the value of %s is not a string, a whole number, a bool, a "+
		"list or a map", name)
}

// word reads the letters of a bool, true or false.
func (p *tfvarsParser) word() string {
	start := p.at
	for p.at < len(p.text) && unicode.IsLetter(rune(p.text[p.at])) {
		p.at++
	}
	return p.text[start:p.at]
}

// number reads a whole number without a sign.
func (p *tfvarsParser) number() string {
	start := p.at
	for p.at < len(p.text) && isDigit(p.text[p.at]) {
		p.at++
	}
	return p.text[start:p.at]
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// rest reads a quoted string after its first quote.
func (p *tfvarsParser) rest(name string) (string, error) {
	var b strings.Builder
	for p.at < len(p.text) {
		c := p.text[p.at]
		switch {
		case c == '"':
			p.at++
			return b.String(), nil
		case c == '\n':
			return "", p.fail("a string of %s does not end on its line", name)
		case c == '\\' && p.at+1 < len(p.text):
			escaped, ok := map[byte]string{'\\': `\`, '"': `"`, 'n': "\n", 'r': "\r",
				't': "\t"}[p.text[p.at+1]]
			if !ok {
				return "", p.fail("a string of %s has an escape that the installer does "+
					"not read", name)
			}
			b.WriteString(escaped)
			p.at += 2
		case strings.HasPrefix(p.text[p.at:], "$${") || strings.HasPrefix(p.text[p.at:], "%%{"):
			b.WriteString(p.text[p.at+1 : p.at+3])
			p.at += 3
		case strings.HasPrefix(p.text[p.at:], "${") || strings.HasPrefix(p.text[p.at:], "%{"):
			return "", p.fail("a string of %s has a template, which the installer does not "+
				"read", name)
		default:
			b.WriteByte(c)
			p.at++
		}
	}
	return "", p.fail("a string of %s does not end", name)
}

func (p *tfvarsParser) list(name string) ([]string, error) {
	list := []string{}
	for {
		p.skip()
		if p.take(']') {
			return list, nil
		}
		if !p.take('"') {
			return nil, p.fail("each item of %s must be a quoted string", name)
		}
		item, err := p.rest(name)
		if err != nil {
			return nil, err
		}
		list = append(list, item)
	}
}

func (p *tfvarsParser) object(name string) (map[string]string, error) {
	table := map[string]string{}
	for {
		p.skip()
		if p.take('}') {
			return table, nil
		}
		var key string
		var err error
		if p.take('"') {
			key, err = p.rest(name)
		} else {
			key, err = p.identifier()
		}
		if err != nil {
			return nil, err
		}
		p.skip()
		if !p.take('=') && !p.take(':') {
			return nil, p.fail("a key of %s has no = or :", name)
		}
		p.skip()
		if !p.take('"') {
			return nil, p.fail("each value of %s must be a quoted string", name)
		}
		if table[key], err = p.rest(name); err != nil {
			return nil, err
		}
	}
}
