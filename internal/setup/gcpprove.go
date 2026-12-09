package setup

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	artifactregistry "google.golang.org/api/artifactregistry/v1"
	"google.golang.org/api/cloudasset/v1"
	crm "google.golang.org/api/cloudresourcemanager/v3"
	compute "google.golang.org/api/compute/v1"
	"google.golang.org/api/iam/v1"
	run "google.golang.org/api/run/v2"
	"google.golang.org/api/secretmanager/v1"
	sqladmin "google.golang.org/api/sqladmin/v1"
	storage "google.golang.org/api/storage/v1"
)

// proofTime is how long the proof of the removal waits for Cloud Asset Inventory, which
// shows a deletion after some minutes.
const proofTime = 10 * time.Minute

// finalBackupTypes are the asset types of the backups of Cloud SQL. The final backup stays
// after the removal, so the proof leaves it out, as the final snapshot on AWS.
var finalBackupTypes = []string{"sqladmin.googleapis.com/Backup",
	"sqladmin.googleapis.com/BackupRun"}

// gcpLeftoverList is one list of the proof: what is left of a kind of resource.
type gcpLeftoverList struct {
	kind string
	list func(ctx context.Context) ([]string, error)
}

// prove checks that nothing of the environment is left: Cloud Asset Inventory by the label
// clanker_env, and lists of the types without labels by the names of the home. It asks
// again while Asset Inventory still shows a resource that was deleted.
func (r *gcpRun) prove(ctx context.Context) error {
	lists, err := r.leftoverLists(ctx)
	if err != nil {
		return err
	}
	left, err := r.awaitClean(ctx, lists)
	if err != nil {
		return err
	}
	if len(left) > 0 {
		for _, line := range left {
			r.log("Left: %s", line)
		}
		return fmt.Errorf("%d resources of the environment %s are left: %s. Remove "+
			"them, or run the removal again", len(left), r.in.Env,
			strings.Join(left, "; "))
	}
	r.log("Nothing of the environment %s is left: Cloud Asset Inventory finds no resource "+
		"with the label clanker_env=%s, and %d lists find no resource named %s, no account "+
		"and no bucket of 00-bootstrap.", r.in.Env, r.in.Env, len(lists)-1, r.homePrefix())
	return nil
}

// awaitClean runs the lists until they find nothing, up to proofTime, and returns what the
// last round found.
func (r *gcpRun) awaitClean(ctx context.Context, lists []gcpLeftoverList) ([]string, error) {
	var left []string
	var listErr error
	limit := cmp.Or(r.GCPInstaller.proofTime, proofTime)
	_, err := r.poll(ctx, int(limit/r.wait())+1, func(try int) bool {
		left, listErr = r.leftovers(ctx, lists)
		if listErr != nil || len(left) == 0 {
			return true
		}
		if try == 1 {
			r.log("%d resources of the environment are left. The step asks again while Cloud "+
				"Asset Inventory catches up, for up to %s.", len(left), limit)
		}
		return false
	})
	if err != nil {
		return nil, err
	}
	return left, listErr
}

// homePrefix is the start of the name of each resource of the home.
func (r *gcpRun) homePrefix() string { return "clanker-" + r.in.Env + "-core" }

// leftovers runs each list and returns what is left, by kind and name.
func (r *gcpRun) leftovers(ctx context.Context, lists []gcpLeftoverList) ([]string, error) {
	left := []string{}
	for _, list := range lists {
		names, err := list.list(ctx)
		if err != nil {
			return nil, fmt.Errorf("list the %s that are left: %w", list.kind, err)
		}
		for _, name := range names {
			left = append(left, list.kind+" "+name)
		}
	}
	return left, nil
}

// leftoverLists are the lists of the proof: Cloud Asset Inventory first, then each type
// that has no labels, by the names of the home.
func (r *gcpRun) leftoverLists(ctx context.Context) ([]gcpLeftoverList, error) {
	assets, err := cloudasset.NewService(ctx, r.options("/cloudasset/")...)
	if err != nil {
		return nil, fmt.Errorf("make the client of Cloud Asset Inventory: %w", err)
	}
	service, err := r.compute(ctx)
	if err != nil {
		return nil, err
	}
	accounts, err := iam.NewService(ctx, r.options("/iam/")...)
	if err != nil {
		return nil, fmt.Errorf("make the client of IAM: %w", err)
	}
	lists := []gcpLeftoverList{{"resources with the label", r.labeledLeft(assets)},
		{"service accounts", r.accountsLeft(accounts)},
		{"custom roles", r.rolesLeft(accounts)}}
	lists = append(lists, r.computeLists(service)...)
	others, err := r.otherLists(ctx)
	if err != nil {
		return nil, err
	}
	return append(lists, others...), nil
}

// labeledLeft lists the resources of the project whose label clanker_env is the environment,
// except the backups of Cloud SQL.
func (r *gcpRun) labeledLeft(service *cloudasset.Service) func(context.Context) ([]string,
	error) {
	return func(ctx context.Context) ([]string, error) {
		left := []string{}
		err := service.V1.SearchAllResources("projects/"+r.vars.Project).
			Query("labels.clanker_env:"+r.in.Env).Pages(ctx,
			func(page *cloudasset.SearchAllResourcesResponse) error {
				for _, result := range page.Results {
					if result.Labels[planTagKey] == r.in.Env &&
						!slices.Contains(finalBackupTypes, result.AssetType) {
						left = append(left, result.AssetType+" "+result.Name)
					}
				}
				return nil
			})
		return left, err
	}
}

// gcpAgentAccounts are the last parts of the names of the service accounts that 00-bootstrap
// makes, clanker-<env>-<part> (platform/modules/gcp/agent-identities): the agent identities
// and the account of the nodes of the cluster. No part of an environment name is core or two
// digits, so these names are of one environment only.
var gcpAgentAccounts = []string{"observer", "planner", "debugger", "apply-10", "apply-20",
	"apply-30", "apply-40", "apply-50", "node"}

// isEnvironmentAccount reports whether an email is of an account of the home, which starts
// with clanker-<env>-core, or of an account of 00-bootstrap.
func (r *gcpRun) isEnvironmentAccount(email string) bool {
	id, _, _ := strings.Cut(email, "@")
	if id == r.homePrefix() || strings.HasPrefix(id, r.homePrefix()+"-") {
		return true
	}
	for _, part := range gcpAgentAccounts {
		if id == "clanker-"+r.in.Env+"-"+part {
			return true
		}
	}
	return false
}

func (r *gcpRun) accountsLeft(service *iam.Service) func(context.Context) ([]string, error) {
	return func(ctx context.Context) ([]string, error) {
		left := []string{}
		err := service.Projects.ServiceAccounts.List("projects/"+r.vars.Project).Pages(ctx,
			func(page *iam.ListServiceAccountsResponse) error {
				for _, account := range page.Accounts {
					if r.isEnvironmentAccount(account.Email) {
						left = append(left, account.Email)
					}
				}
				return nil
			})
		return left, err
	}
}

// gcpCustomRoleSuffixes are the ends of the IDs of the custom roles that the home stack and
// 00-bootstrap make, clanker_<env>_<suffix> with the hyphens of the environment as
// underscores. The names of two environments can give the same prefix, so the proof names
// each role by its whole ID. A test reads the .tf files and fails for a role not named here.
var gcpCustomRoleSuffixes = []string{"core_model", "core_settings", "address_labels"}

// customRoleIDs are the IDs of the custom roles of the environment.
func (r *gcpRun) customRoleIDs() []string {
	base := "clanker_" + strings.ReplaceAll(r.in.Env, "-", "_") + "_"
	ids := []string{}
	for _, suffix := range gcpCustomRoleSuffixes {
		ids = append(ids, base+suffix)
	}
	return ids
}

// rolesLeft lists the custom roles of the home and of 00-bootstrap, which carry no labels.
// A role that was deleted stays in the project for some days with deleted set, and the
// provider undeletes it when the environment is installed again, so it is not left.
func (r *gcpRun) rolesLeft(service *iam.Service) func(context.Context) ([]string, error) {
	ids := r.customRoleIDs()
	return func(ctx context.Context) ([]string, error) {
		left := []string{}
		err := service.Projects.Roles.List("projects/"+r.vars.Project).ShowDeleted(true).
			Pages(ctx, func(page *iam.ListRolesResponse) error {
				for _, role := range page.Roles {
					if !role.Deleted && slices.Contains(ids, path.Base(role.Name)) {
						left = append(left, role.Name)
					}
				}
				return nil
			})
		return left, err
	}
}

// computeLists are the lists of the resources of Compute Engine: the firewall rules, the
// regional parts of the network and of the load balancer, the VMs with their disks and their
// groups, in whatever zone they are, the templates of the core and its images. The VMs, the
// disks, the templates and the images carry the label too, so Asset Inventory finds them
// first; the lists name them again by the names of the home.
func (r *gcpRun) computeLists(service *compute.Service) []gcpLeftoverList {
	project, region := r.vars.Project, r.vars.Region
	named := func(kind string, call func(ctx context.Context) (any, error)) gcpLeftoverList {
		return gcpLeftoverList{kind: kind, list: func(ctx context.Context) ([]string, error) {
			names, err := itemNames(call(ctx))
			return r.homeNames(names), err
		}}
	}
	zoned := func(kind, key string, call func(ctx context.Context) (any, error)) gcpLeftoverList {
		return gcpLeftoverList{kind: kind, list: func(ctx context.Context) ([]string, error) {
			list, err := call(ctx)
			names, err := zonedNames(list, err, key)
			return r.homeNames(names), err
		}}
	}
	return []gcpLeftoverList{
		named("firewall rules", func(ctx context.Context) (any, error) {
			return service.Firewalls.List(project).Context(ctx).Do()
		}),
		named("subnets", func(ctx context.Context) (any, error) {
			return service.Subnetworks.List(project, region).Context(ctx).Do()
		}),
		named("Cloud Routers", func(ctx context.Context) (any, error) {
			return service.Routers.List(project, region).Context(ctx).Do()
		}),
		named("health checks", func(ctx context.Context) (any, error) {
			return service.RegionHealthChecks.List(project, region).Context(ctx).Do()
		}),
		named("backend services", func(ctx context.Context) (any, error) {
			return service.RegionBackendServices.List(project, region).Context(ctx).Do()
		}),
		named("URL maps", func(ctx context.Context) (any, error) {
			return service.RegionUrlMaps.List(project, region).Context(ctx).Do()
		}),
		named("HTTPS proxies", func(ctx context.Context) (any, error) {
			return service.RegionTargetHttpsProxies.List(project, region).Context(ctx).Do()
		}),
		named("SSL policies", func(ctx context.Context) (any, error) {
			return service.RegionSslPolicies.List(project, region).Context(ctx).Do()
		}),
		zoned("VMs", "instances", func(ctx context.Context) (any, error) {
			return service.Instances.AggregatedList(project).Context(ctx).Do()
		}),
		zoned("disks", "disks", func(ctx context.Context) (any, error) {
			return service.Disks.AggregatedList(project).Context(ctx).Do()
		}),
		zoned("instance groups", "instanceGroups", func(ctx context.Context) (any, error) {
			return service.InstanceGroups.AggregatedList(project).Context(ctx).Do()
		}),
		zoned("managed instance groups", "instanceGroupManagers", func(ctx context.Context) (
			any, error) {
			return service.InstanceGroupManagers.AggregatedList(project).Context(ctx).Do()
		}),
		named("instance templates", func(ctx context.Context) (any, error) {
			return service.RegionInstanceTemplates.List(project, region).Context(ctx).Do()
		}),
		named("images", func(ctx context.Context) (any, error) {
			return service.Images.List(project).Context(ctx).Do()
		}),
	}
}

// zonedNames returns the names of the items of an aggregated list of Compute Engine, or the
// error of its call. Such a list has its items by scope, and each scope holds its resources
// below the key of their kind, such as instanceGroups.
func zonedNames(list any, err error, key string) ([]string, error) {
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(list)
	if err != nil {
		return nil, fmt.Errorf("read a list of Compute Engine: %w", err)
	}
	var parsed struct {
		Items map[string]map[string][]struct {
			Name string `json:"name"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("read a list of Compute Engine: %w", err)
	}
	names := []string{}
	for _, scope := range parsed.Items {
		for _, item := range scope[key] {
			names = append(names, item.Name)
		}
	}
	return names, nil
}

// itemNames returns the names of the items of a list of Compute Engine, or the error of its
// call. Each list of Compute Engine has its items in items, each with its name.
func itemNames(list any, err error) ([]string, error) {
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(list)
	if err != nil {
		return nil, fmt.Errorf("read a list of Compute Engine: %w", err)
	}
	var parsed struct {
		Items []struct {
			Name string `json:"name"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("read a list of Compute Engine: %w", err)
	}
	names := make([]string, 0, len(parsed.Items))
	for _, item := range parsed.Items {
		names = append(names, item.Name)
	}
	return names, nil
}

// homeNames keeps the names of the home: clanker-<env>-core and the names that start with
// clanker-<env>-core-.
func (r *gcpRun) homeNames(names []string) []string {
	kept := []string{}
	for _, name := range names {
		if name == r.homePrefix() || strings.HasPrefix(name, r.homePrefix()+"-") {
			kept = append(kept, name)
		}
	}
	return kept
}

// otherLists are the lists of the secrets of the environment, the buckets of 00-bootstrap,
// the instances of Cloud SQL of the home, the backups of its upgrades, the members of the
// project policy that are accounts of the environment, and the jobs of the runners and the
// repositories of the images, which carry the label too.
func (r *gcpRun) otherLists(ctx context.Context) ([]gcpLeftoverList, error) {
	secrets, err := secretmanager.NewService(ctx, r.options("/secretmanager/")...)
	if err != nil {
		return nil, fmt.Errorf("make the client of Secret Manager: %w", err)
	}
	sql, err := sqladmin.NewService(ctx, r.options("/sqladmin/")...)
	if err != nil {
		return nil, fmt.Errorf("make the client of Cloud SQL: %w", err)
	}
	projects, err := crm.NewService(ctx, r.options("/cloudresourcemanager/")...)
	if err != nil {
		return nil, fmt.Errorf("make the client of Cloud Resource Manager: %w", err)
	}
	jobs, err := run.NewService(ctx, r.options("/run/")...)
	if err != nil {
		return nil, fmt.Errorf("make the client of Cloud Run: %w", err)
	}
	registry, err := artifactregistry.NewService(ctx, r.options("/artifactregistry/")...)
	if err != nil {
		return nil, fmt.Errorf("make the client of Artifact Registry: %w", err)
	}
	buckets, err := storage.NewService(ctx, r.options("/storage/v1/")...)
	if err != nil {
		return nil, fmt.Errorf("make the client of Cloud Storage: %w", err)
	}
	return []gcpLeftoverList{{"secrets", r.secretsLeft(secrets)},
		{"buckets of 00-bootstrap", r.bucketsLeft(buckets)},
		{"Cloud SQL instances", r.instancesLeft(sql)},
		{"backups of upgrades", r.upgradeBackupsLeft(sql)},
		{"members of the IAM policy of the project", r.membersLeft(projects)},
		{"Cloud Run jobs", r.jobsLeft(jobs)},
		{"Artifact Registry repositories", r.repositoriesLeft(registry)}}, nil
}

// location is the region of the home as the parent of its regional resources.
func (r *gcpRun) location() string {
	return "projects/" + r.vars.Project + "/locations/" + r.vars.Region
}

// jobsLeft lists the Cloud Run jobs of the home: the jobs of the runners.
func (r *gcpRun) jobsLeft(service *run.Service) func(context.Context) ([]string, error) {
	return func(ctx context.Context) ([]string, error) {
		names := []string{}
		err := service.Projects.Locations.Jobs.List(r.location()).Pages(ctx,
			func(page *run.GoogleCloudRunV2ListJobsResponse) error {
				for _, job := range page.Jobs {
					names = append(names, path.Base(job.Name))
				}
				return nil
			})
		return r.homeNames(names), err
	}
}

// repositoriesLeft lists the repositories of Artifact Registry of the home: the images of
// the release, with the runner images, and the remote repository of quay.io.
func (r *gcpRun) repositoriesLeft(service *artifactregistry.Service) func(context.Context) (
	[]string, error) {
	return func(ctx context.Context) ([]string, error) {
		names := []string{}
		err := service.Projects.Locations.Repositories.List(r.location()).Pages(ctx,
			func(page *artifactregistry.ListRepositoriesResponse) error {
				for _, repository := range page.Repositories {
					names = append(names, path.Base(repository.Name))
				}
				return nil
			})
		return r.homeNames(names), err
	}
}

// upgradeBackupsLeft lists the on-demand backups of the upgrades of the database of the
// home, which Cloud SQL keeps after the deletion of the instance. The final backup and the
// automatic backups, which Cloud SQL deletes itself, are not of this list.
func (r *gcpRun) upgradeBackupsLeft(service *sqladmin.Service) func(context.Context) (
	[]string, error) {
	return func(ctx context.Context) ([]string, error) {
		left := []string{}
		err := service.Backups.ListBackups("projects/"+r.vars.Project).Pages(ctx,
			func(page *sqladmin.ListBackupsResponse) error {
				for _, backup := range page.Backups {
					if backup.Instance == r.homePrefix() && backup.Type == "ON_DEMAND" &&
						strings.HasPrefix(backup.Description, upgradeBackupPrefix) {
						left = append(left, backup.Name+" ("+backup.Description+")")
					}
				}
				return nil
			})
		return left, err
	}
}

// bucketsLeft lists the buckets of 00-bootstrap that exist: the state, the evidence and the
// backup bucket. Their names do not start with clanker-, so the other lists miss them.
func (r *gcpRun) bucketsLeft(service *storage.Service) func(context.Context) ([]string,
	error) {
	return func(ctx context.Context) ([]string, error) {
		left := []string{}
		for _, bucket := range gcpBootstrapBuckets(r.vars.Project, r.in.Env) {
			_, err := service.Buckets.Get(bucket).Fields("name").Context(ctx).Do()
			switch {
			case err == nil:
				left = append(left, bucket)
			case googleStatus(err) != http.StatusNotFound:
				return nil, err
			}
		}
		return left, nil
	}
}

// secretsLeft lists the secrets clanker-<env>-*: the settings of the core and of Keycloak,
// the setting CLANKER_GCP_BOOTSTRAP and the database secret of 00-bootstrap.
func (r *gcpRun) secretsLeft(service *secretmanager.Service) func(context.Context) ([]string,
	error) {
	return func(ctx context.Context) ([]string, error) {
		prefix := "clanker-" + r.in.Env + "-"
		left := []string{}
		err := service.Projects.Secrets.List("projects/"+r.vars.Project).
			Filter("name:"+prefix).Pages(ctx, func(page *secretmanager.ListSecretsResponse) error {
			for _, secret := range page.Secrets {
				id := secret.Name[strings.LastIndex(secret.Name, "/")+1:]
				if strings.HasPrefix(id, prefix) {
					left = append(left, id)
				}
			}
			return nil
		})
		return left, err
	}
}

func (r *gcpRun) instancesLeft(service *sqladmin.Service) func(context.Context) ([]string,
	error) {
	return func(ctx context.Context) ([]string, error) {
		list, err := service.Instances.List(r.vars.Project).Context(ctx).Do()
		if err != nil {
			return nil, err
		}
		names := []string{}
		for _, instance := range list.Items {
			names = append(names, instance.Name)
		}
		return r.homeNames(names), nil
	}
}

// membersLeft lists the members of the IAM policy of the project that are accounts of the
// home or of 00-bootstrap, also as deleted accounts.
func (r *gcpRun) membersLeft(service *crm.Service) func(context.Context) ([]string, error) {
	return func(ctx context.Context) ([]string, error) {
		// Version 3 shows the bindings with conditions too.
		policy, err := service.Projects.GetIamPolicy("projects/"+r.vars.Project,
			&crm.GetIamPolicyRequest{Options: &crm.GetPolicyOptions{
				RequestedPolicyVersion: 3}}).Context(ctx).Do()
		if err != nil {
			return nil, err
		}
		left := []string{}
		for _, binding := range policy.Bindings {
			for _, member := range binding.Members {
				_, account, found := strings.Cut(member, "serviceAccount:")
				if found && r.isEnvironmentAccount(account) {
					left = append(left, binding.Role+" "+member)
				}
			}
		}
		return left, nil
	}
}
