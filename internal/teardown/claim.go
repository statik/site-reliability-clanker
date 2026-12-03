package teardown

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
	"time"
)

// PlatformLabel selects the objects that the layer 40-platform makes. Each has it.
const PlatformLabel = "clanker_layer=40-platform"

// Claim is a PersistentVolumeClaim.
type Claim struct {
	Namespace string
	Name      string
}

func (c Claim) String() string { return c.Namespace + "/" + c.Name }

// objectMeta holds the fields of the metadata of an object that the package reads.
type objectMeta struct {
	Name              string           `json:"name"`
	Namespace         string           `json:"namespace"`
	DeletionTimestamp string           `json:"deletionTimestamp"`
	OwnerReferences   []ownerReference `json:"ownerReferences"`
}

type ownerReference struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Controller bool   `json:"controller"`
}

type volume struct {
	PersistentVolumeClaim *struct {
		ClaimName string `json:"claimName"`
	} `json:"persistentVolumeClaim"`
}

type pod struct {
	Metadata objectMeta `json:"metadata"`
	Spec     struct {
		NodeName string   `json:"nodeName"`
		Volumes  []volume `json:"volumes"`
	} `json:"spec"`
	Status struct {
		Phase string `json:"phase"`
	} `json:"status"`
}

// mounts reports whether the pod has a volume of the claim.
func (p pod) mounts(claim string) bool {
	return slices.ContainsFunc(p.Spec.Volumes, func(v volume) bool {
		return v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == claim
	})
}

type objectList[T any] struct {
	Items []T `json:"items"`
}

// list reads the items of a list of the API.
func list[T any](ctx context.Context, c *Client, path string) ([]T, error) {
	var answer objectList[T]
	if err := c.get(ctx, path, &answer); err != nil {
		return nil, err
	}
	return answer.Items, nil
}

// PlatformClaims lists the claims that the layer 40-platform made: <name>-shared of each pack.
func (c *Client) PlatformClaims(ctx context.Context) ([]Claim, error) {
	type claim struct {
		Metadata objectMeta `json:"metadata"`
	}
	items, err := list[claim](ctx, c, "/api/v1/persistentvolumeclaims?labelSelector="+
		url.QueryEscape(PlatformLabel))
	if err != nil {
		return nil, fmt.Errorf("list the claims of 40-platform: %w", err)
	}
	claims := []Claim{}
	for _, item := range items {
		claims = append(claims, Claim{Namespace: item.Metadata.Namespace, Name: item.Metadata.Name})
	}
	return claims, nil
}

// ReleaseClaims releases each claim of the layer 40-platform with ReleaseClaim.
func (c *Client) ReleaseClaims(ctx context.Context, timeout time.Duration, log io.Writer) error {
	claims, err := c.PlatformClaims(ctx)
	if err != nil {
		return err
	}
	if len(claims) == 0 {
		fmt.Fprintln(log, "No claim of 40-platform is left.")
	}
	for _, claim := range claims {
		if err := c.ReleaseClaim(ctx, claim, timeout, log); err != nil {
			return err
		}
	}
	return nil
}

// ReleaseClaim deletes each pod that mounts the claim, with the object that controls the
// pod, and waits until no pod mounts the claim. A pod that an application started, such as
// the server of a JupyterHub user, is in no Helm release, so the destroy of the application
// leaves it running, and the claim then stays Terminating. The controller goes first, so
// that it does not start the pod again.
func (c *Client) ReleaseClaim(ctx context.Context, claim Claim, timeout time.Duration,
	log io.Writer) error {
	pods, err := c.podsOf(ctx, claim)
	if err != nil {
		return err
	}
	if len(pods) == 0 {
		fmt.Fprintf(log, "No pod mounts the claim %s.\n", claim)
		return nil
	}
	targets := []target{}
	for _, p := range pods {
		top, err := c.controller(ctx, p)
		if err != nil {
			return err
		}
		targets = append(targets, top, target{path: podPath(p.Metadata), what: podName(p)})
	}
	deleted := []string{}
	for _, t := range targets {
		if slices.Contains(deleted, t.what) {
			continue
		}
		if err := c.remove(ctx, t.path); err != nil {
			return fmt.Errorf("delete %s, which keeps the claim %s: %w", t.what, claim, err)
		}
		deleted = append(deleted, t.what)
	}
	fmt.Fprintf(log, "The claim %s was mounted. Deleted: %s.\n", claim, strings.Join(deleted, ", "))
	return c.waitFree(ctx, claim, timeout, log)
}

// target is an object to delete: its path in the API and its kind and name.
type target struct {
	path string
	what string
}

func podPath(meta objectMeta) string {
	return "/api/v1/namespaces/" + meta.Namespace + "/pods/" + meta.Name
}

func podName(p pod) string { return "pod " + p.Metadata.Name }

// controllers are the kinds of controller whose objects ReleaseClaim deletes, by API version
// and kind, with the path of their collection in a namespace.
var controllers = map[string]string{
	"apps/v1 ReplicaSet":  "/apis/apps/v1/namespaces/%s/replicasets/%s",
	"apps/v1 Deployment":  "/apis/apps/v1/namespaces/%s/deployments/%s",
	"apps/v1 StatefulSet": "/apis/apps/v1/namespaces/%s/statefulsets/%s",
	"apps/v1 DaemonSet":   "/apis/apps/v1/namespaces/%s/daemonsets/%s",
	"batch/v1 Job":        "/apis/batch/v1/namespaces/%s/jobs/%s",
	"batch/v1 CronJob":    "/apis/batch/v1/namespaces/%s/cronjobs/%s",
}

// controller returns the top controller of a pod, such as the Deployment of its ReplicaSet,
// or the pod itself when no controller of a known kind controls it.
func (c *Client) controller(ctx context.Context, p pod) (target, error) {
	top := target{path: podPath(p.Metadata), what: podName(p)}
	refs := p.Metadata.OwnerReferences
	for range 3 {
		ref := slices.IndexFunc(refs, func(r ownerReference) bool { return r.Controller })
		if ref < 0 {
			return top, nil
		}
		format, known := controllers[refs[ref].APIVersion+" "+refs[ref].Kind]
		if !known {
			return top, nil
		}
		path := fmt.Sprintf(format, p.Metadata.Namespace, refs[ref].Name)
		var owner struct {
			Metadata objectMeta `json:"metadata"`
		}
		err := c.get(ctx, path, &owner)
		if errors.Is(err, errNotFound) {
			return top, nil
		}
		if err != nil {
			return target{}, fmt.Errorf("read the controller of pod %s: %w", p.Metadata.Name, err)
		}
		top = target{path: path, what: strings.ToLower(refs[ref].Kind) + " " + refs[ref].Name}
		refs = owner.Metadata.OwnerReferences
	}
	return top, nil
}

// podsOf lists the pods of the namespace of the claim that mount it.
func (c *Client) podsOf(ctx context.Context, claim Claim) ([]pod, error) {
	pods, err := list[pod](ctx, c, "/api/v1/namespaces/"+claim.Namespace+"/pods")
	if errors.Is(err, errNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list the pods of %s: %w", claim.Namespace, err)
	}
	mounting := []pod{}
	for _, p := range pods {
		if p.mounts(claim.Name) {
			mounting = append(mounting, p)
		}
	}
	return mounting, nil
}

// waitFree waits until no pod mounts the claim. It fails after timeout with each pod that
// still mounts it.
func (c *Client) waitFree(ctx context.Context, claim Claim, timeout time.Duration,
	log io.Writer) error {
	var left []pod
	err := c.wait(ctx, timeout, func() (bool, error) {
		var err error
		left, err = c.podsOf(ctx, claim)
		return len(left) == 0, err
	})
	if errors.Is(err, errTimeout) {
		names := []string{}
		for _, p := range left {
			names = append(names, describePod(p))
		}
		return fmt.Errorf("after %s, pods still mount the claim %s, so its destroy would "+
			"wait: %s. A pod ends when the kubelet of its node confirms it; a pod on a node "+
			"that is gone stays until the node is removed", timeout, claim,
			strings.Join(names, "; "))
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(log, "No pod mounts the claim %s now.\n", claim)
	return nil
}

func describePod(p pod) string {
	text := p.Metadata.Name + " (" + p.Status.Phase
	if p.Spec.NodeName != "" {
		text += " on node " + p.Spec.NodeName
	}
	if p.Metadata.DeletionTimestamp != "" {
		text += ", deleted at " + p.Metadata.DeletionTimestamp
	}
	for _, ref := range p.Metadata.OwnerReferences {
		if ref.Controller {
			text += ", controlled by " + ref.Kind + " " + ref.Name
		}
	}
	return text + ")"
}

var errTimeout = errors.New("timeout")

// wait calls done every Poll until it reports true, and returns errTimeout after timeout.
func (c *Client) wait(ctx context.Context, timeout time.Duration,
	done func() (bool, error)) error {
	deadline := time.Now().Add(timeout)
	for {
		finished, err := done()
		if err != nil || finished {
			return err
		}
		if time.Now().After(deadline) {
			return errTimeout
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(c.Poll):
		}
	}
}
