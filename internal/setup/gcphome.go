package setup

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
)

// GCPHomeVars are the inputs of the home stack on Google Cloud (internal/setup/stack/gcp),
// with the names of its variables. The installer keeps them in home.tfvars.json, which
// OpenTofu reads as JSON.
type GCPHomeVars struct {
	Env     string `json:"env_name"`
	Project string `json:"project_id"`
	Region  string `json:"region"`
	// Network is projects/<project>/global/networks/<name>, Subnet
	// projects/<project>/regions/<region>/subnetworks/<name>.
	Network string `json:"network"`
	Subnet  string `json:"subnet"`
	// ProxyRange is the range of the proxy-only subnet of the region. ProxyExists says that
	// the network has it already, and NATExists that a Cloud NAT gateway covers the subnet.
	ProxyRange   string `json:"proxy_subnet_range"`
	ProxyExists  bool   `json:"proxy_subnet_exists"`
	NATExists    bool   `json:"nat_exists"`
	Domain       string `json:"dns_domain"`
	DatabaseTier string `json:"database_tier,omitempty"`
	BackupDays   int    `json:"database_backup_days,omitempty"`
	T3Approvers  int    `json:"t3_approvers,omitempty"`
	// VertexModels are the Gemini models of some roles of the core, by role. A role without
	// one uses the default of the core.
	VertexModels map[string]string `json:"vertex_models,omitempty"`
}

// readGCPVars reads home.tfvars.json, and says whether it exists.
func readGCPVars(path string) (GCPHomeVars, bool, error) {
	var vars GCPHomeVars
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return vars, false, nil
	}
	if err != nil {
		return vars, false, fmt.Errorf("read %s: %w", path, err)
	}
	if err := json.Unmarshal(data, &vars); err != nil {
		return vars, false, fmt.Errorf("read %s: %w", path, err)
	}
	return vars, true, nil
}

// writeGCPVars writes home.tfvars.json, readable only by its owner.
func writeGCPVars(path string, vars GCPHomeVars) error {
	data, err := json.MarshalIndent(vars, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the inputs of the home stack: %w", err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	// WriteFile keeps the mode of a file that exists.
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("make %s readable only by you: %w", path, err)
	}
	return nil
}

// GCPHomeOutputs are the outputs of the home stack on Google Cloud that are not secret.
type GCPHomeOutputs struct {
	CoreURL       string   `json:"core_url"`
	IDPURL        string   `json:"idp_url"`
	OIDCIssuer    string   `json:"oidc_issuer"`
	AdminEmail    string   `json:"admin_email"`
	ApproverEmail string   `json:"approver_email"`
	CoreAccount   string   `json:"core_service_account"`
	NameServers   []string `json:"name_servers"`
	Domain        string   `json:"dns_domain"`
	Certificate   string   `json:"certificate"`
	LoadBalancer  string   `json:"load_balancer_address"`
	Database      string   `json:"database_instance"`
	ImageRegistry string   `json:"image_registry"`
	Keycloak      string   `json:"keycloak_instance"`
	// ImageBucket is the bucket of the import of the image of the core. CoreZone is the zone
	// of the group of the core, and CoreGroup its name, or empty before phase 2.
	ImageBucket string `json:"image_bucket"`
	CoreZone    string `json:"core_zone"`
	CoreGroup   string `json:"core_group"`
}

// denyGuardChoice is the choice of the person about the IAM deny policy of the guard of
// 00-bootstrap (platform/stacks/gcp/README.md, "Guard"). Without the permission to create
// it, the person must choose to run without it; the record keeps why and when.
type denyGuardChoice struct {
	Enabled  bool   `json:"enabled"`
	Reason   string `json:"reason,omitempty"`
	ChosenAt string `json:"chosen_at,omitempty"`
}

// gcpRecord is what the installer did on Google Cloud, in install.json. It holds no secret,
// so the next run can resume and the removal finds what is outside the state.
type gcpRecord struct {
	Env     string `json:"env"`
	Project string `json:"project"`
	// Access is how people reach the load balancer: AccessNetwork or AccessTunnel.
	Access    string           `json:"access"`
	DenyGuard *denyGuardChoice `json:"deny_guard,omitempty"`
	Outputs   GCPHomeOutputs   `json:"outputs"`
	// FinalBackup is the backup that Cloud SQL took when the removal deleted the database.
	// The record keeps it after the removal, until a new installation starts.
	FinalBackup string `json:"final_backup,omitempty"`
	Installed   bool   `json:"installed"`
	// Images are the images of the core that the installer made, in order.
	Images []gcpImage `json:"images,omitempty"`
	// CoreImage is the image of the core that the last phase 2 that passed applied, as
	// projects/<project>/global/images/<name>: phase 1 of the next run keeps it.
	CoreImage string `json:"core_image,omitempty"`
	// CheckedImages are the images whose core was healthy behind the load balancer, the
	// newest last. The pruning keeps the last two.
	CheckedImages []string `json:"checked_images,omitempty"`
	// Runner is the runner image that the installer copied into the image registry of the
	// home. RunnerDigest is the digest that the last phase 2 that passed gave the jobs of the
	// runners: phase 1 of the next run keeps it.
	Runner       gcpRunnerImage `json:"runner,omitzero"`
	RunnerDigest string         `json:"runner_digest,omitempty"`
	// UpgradeBackup is the description of the backup of the database that the run took
	// before its phase 2 replaced the core of an older image.
	UpgradeBackup string `json:"upgrade_backup,omitempty"`
}

// gcpImage is an image of the core that the installer made from a disk image: its name, the
// release and the SHA-256 of the disk image.
type gcpImage struct {
	Name    string `json:"name"`
	Release string `json:"release"`
	SHA256  string `json:"sha256"`
}

func readGCPRecord(path string) (gcpRecord, error) {
	var record gcpRecord
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return record, nil
	}
	if err != nil {
		return record, fmt.Errorf("read the record of the installer: %w", err)
	}
	if err := json.Unmarshal(data, &record); err != nil {
		return record, fmt.Errorf("read %s: %w; it is the record of the installer, and a "+
			"removal needs it", path, err)
	}
	return record, nil
}

func writeGCPRecord(path string, record gcpRecord) error {
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the record of the installer: %w", err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("write the record of the installer: %w", err)
	}
	return nil
}

// gcpEnvPattern is the rule of 00-bootstrap on Google Cloud: 3 to 13 characters, so that
// clanker-<env>-core-idp fits the 30 characters of a service account ID, and no part
// between hyphens that is core or two digits.
var (
	gcpEnvPattern   = regexp.MustCompile(`^[a-z][a-z0-9-]{1,11}[a-z0-9]$`)
	gcpEnvForbidden = regexp.MustCompile(`(^|-)(core|[0-9]{2})(-|$)`)
	gcpRegion       = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+$`)
	gcpNetwork      = regexp.MustCompile(
		`^projects/([a-z][a-z0-9-]{4,28}[a-z0-9])/global/networks/[a-z]([-a-z0-9]{0,61}[a-z0-9])?$`)
	gcpSubnet = regexp.MustCompile(`^projects/([a-z][a-z0-9-]{4,28}[a-z0-9])/regions/` +
		`([a-z0-9-]+)/subnetworks/([a-z]([-a-z0-9]{0,61}[a-z0-9])?)$`)
)

// CheckGCPEnv checks the name of an environment on Google Cloud: the rule of env_name in
// platform/stacks/gcp/00-bootstrap.
func CheckGCPEnv(env string) error {
	if !gcpEnvPattern.MatchString(env) || gcpEnvForbidden.MatchString(env) {
		return fmt.Errorf("the environment name %q is not valid on Google Cloud: use 3 to 13 "+
			"lowercase letters, digits or hyphens, start with a letter, and have no part "+
			"between hyphens that is core or two digits", env)
	}
	return nil
}
