package forge

import (
	"testing"
)

// The addition of a pack merges its files on main and records the release tree with them on
// upstream. The next start with the same release proposes nothing, and the next release
// merges its change of the files of the pack into main with no conflict.
func TestARecordedReleaseTreeProposesNothingAndMergesTheNextRelease(t *testing.T) {
	f, _ := firstRelease(t)
	pack := map[string]string{"stacks/aws/50-app/app-coder.tf": "module \"app_coder\" {}\n"}
	handChange(t, f, "add-coder", map[string]string{
		"platform/stacks/aws/50-app/app-coder.tf": "module \"app_coder\" {}\n"})
	if err := f.RecordRelease(repo, release(pack), "v1"); err != nil {
		t.Fatal(err)
	}
	if read(t, f, UpstreamBranch, "platform/stacks/aws/50-app/app-coder.tf") == "" {
		t.Fatal("upstream has no file of the added pack")
	}
	if p, found := prepare(t, f, "v1", pack); found {
		t.Fatalf("a start after the addition proposed %+v", p)
	}
	newer := map[string]string{"stacks/aws/50-app/app-coder.tf": "module \"app_coder\" {\n}\n"}
	p, found := prepare(t, f, "v2", newer)
	if !found || len(p.Conflicts) != 0 || len(p.Paths) != 1 ||
		read(t, f, p.Branch, "platform/stacks/aws/50-app/app-coder.tf") !=
			"module \"app_coder\" {\n}\n" {
		t.Fatalf("the next release: %+v, %t", p, found)
	}
}
