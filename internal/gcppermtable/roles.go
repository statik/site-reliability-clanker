package gcppermtable

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"

	"go.yaml.in/yaml/v3"
)

// RolesPath is the place of the snapshot of the predefined roles in the platform repository.
const RolesPath = "platform/stacks/gcp/role-permissions.yaml"

// RoleSnapshot holds the permissions of the predefined roles that the agent identities are
// bound to: platform/stacks/gcp/role-permissions.yaml. Source says where they come from.
type RoleSnapshot struct {
	Source string              `yaml:"source"`
	Roles  map[string][]string `yaml:"roles"`
}

// LoadRoles reads the snapshot of the predefined roles. An unknown field is an error.
func LoadRoles(path string) (RoleSnapshot, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return RoleSnapshot{}, fmt.Errorf("read the roles: %w", err)
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var snapshot RoleSnapshot
	if err := decoder.Decode(&snapshot); err != nil {
		return RoleSnapshot{}, fmt.Errorf("read the roles %s: %w", path, err)
	}
	if len(snapshot.Roles) == 0 {
		return RoleSnapshot{}, fmt.Errorf("the roles %s list no role", path)
	}
	return snapshot, nil
}

// snapshotHeader starts the file of the snapshot.
const snapshotHeader = `# The permissions of the predefined roles that platform/modules/gcp/agent-identities binds.
# ` + "`permaudit gcp-check`" + ` reads it to tell what each agent identity can do, offline: a role
# binding grants each permission of its role. A predefined role that the module binds and that
# this file lacks fails the check.
#
# Refresh it from the IAM API, which needs no billing:
#
#   clanker gcp audit roles --out FILE ROLE...
#
`

// WriteRoles writes a snapshot in the form that LoadRoles reads, with the roles and their
// permissions sorted.
func WriteRoles(w io.Writer, snapshot RoleSnapshot) error {
	var out bytes.Buffer
	out.WriteString(snapshotHeader)
	fmt.Fprintf(&out, "source: %q\nroles:\n", snapshot.Source)
	for _, role := range slices.Sorted(maps.Keys(snapshot.Roles)) {
		fmt.Fprintf(&out, "  %s:\n", role)
		for _, permission := range slices.Sorted(slices.Values(snapshot.Roles[role])) {
			fmt.Fprintf(&out, "    - %s\n", permission)
		}
	}
	_, err := w.Write(out.Bytes())
	return err
}
