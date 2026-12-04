package gcppermtable

import "testing"

func TestEvaluate(t *testing.T) {
	const object = "projects/_/buckets/state/objects/dev/10-network/default.tflock"
	const window = `request.time >= timestamp("2026-01-01T00:00:00Z")`
	cases := []struct {
		expression, name string
		want             truth
	}{
		{`resource.name == "projects/_/buckets/state"`, "projects/_/buckets/state", yes},
		{`resource.name != "projects/_/buckets/state"`, "projects/_/buckets/state", no},
		{`resource.name.startsWith("projects/_/buckets/state/objects/dev/")`, object, yes},
		{`resource.name.startsWith("projects/_/buckets/state/objects/prod/")`, object, no},
		{`resource.name.endsWith(".tflock")`, object, yes},
		{`resource.name.startsWith("projects/_/buckets/state/objects/dev/") && ` +
			`resource.name.endsWith(".tfstate")`, object, no},
		{`resource.name == "x" || resource.name.endsWith(".tflock")`, object, yes},
		{`!(resource.name.endsWith(".tflock"))`, object, no},
		{window, object, yes},
		{window + ` && resource.name.endsWith(".tfstate")`, object, no},
		{`resource.type == "storage.googleapis.com/Object"`, object, maybe},
		{`resource.name.extract("{x}") == "y"`, object, maybe},
		{`resource.name.startsWith("unclosed`, object, maybe},
		{`resource.name == "a" == "b"`, object, maybe},
		{`resource.name.startsWith("projects/p/instances/clanker-dev-30-")`,
			"projects/p/instances/clanker-dev-30-postgres-*", yes},
		{`resource.name.startsWith("projects/p/instances/clanker-dev-30-postgres-abc")`,
			"projects/p/instances/clanker-dev-30-postgres-*", maybe},
		{`resource.name.startsWith("projects/p/instances/clanker-dev-core-")`,
			"projects/p/instances/clanker-dev-30-postgres-*", no},
		{`resource.name.endsWith("-abc")`, "projects/p/instances/clanker-dev-30-*", maybe},
		{`resource.name == "projects/p/instances/clanker-dev-30-x"`,
			"projects/p/instances/clanker-dev-30-*", maybe},
		{`resource.name == "projects/p/instances/other"`,
			"projects/p/instances/clanker-dev-30-*", no},
	}
	for _, c := range cases {
		if got := evaluate(c.expression, c.name); got != c.want {
			t.Errorf("evaluate(%s, %s) = %d, want %d", c.expression, c.name, got, c.want)
		}
	}
}

func TestResourceName(t *testing.T) {
	cases := map[string]string{
		"": "projects/p",
		"//storage.googleapis.com/projects/_/buckets/b/objects/o": "projects/_/buckets/b/objects/o",
		"//cloudsql.googleapis.com/projects/p/instances/i":        "projects/p/instances/i",
	}
	for full, want := range cases {
		if got := resourceName(full, "p"); got != want {
			t.Errorf("resourceName(%q) = %q, want %q", full, got, want)
		}
	}
}
