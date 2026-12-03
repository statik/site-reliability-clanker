package teardown

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// ReleaseCloudResources deletes the cloud resources that controllers in the cluster made
// for objects that are gone or going, and waits until they are gone: the load balancers of
// the Services of type LoadBalancer, and the volumes of released claims. The controllers
// run in the cluster and need its network, so this runs before the layers below
// 40-platform go.
func (c *Client) ReleaseCloudResources(ctx context.Context, timeout time.Duration,
	log io.Writer) error {
	if err := c.DeleteLoadBalancers(ctx, timeout, log); err != nil {
		return err
	}
	return c.WaitVolumes(ctx, timeout, log)
}

type service struct {
	Metadata objectMeta `json:"metadata"`
	Spec     struct {
		Type string `json:"type"`
	} `json:"spec"`
}

func (s service) String() string { return s.Metadata.Namespace + "/" + s.Metadata.Name }

// loadBalancers lists the Services of type LoadBalancer of every namespace.
func (c *Client) loadBalancers(ctx context.Context) ([]service, error) {
	services, err := list[service](ctx, c, "/api/v1/services")
	if err != nil {
		return nil, fmt.Errorf("list the Services: %w", err)
	}
	found := []service{}
	for _, s := range services {
		if s.Spec.Type == "LoadBalancer" {
			found = append(found, s)
		}
	}
	return found, nil
}

// DeleteLoadBalancers deletes each Service of type LoadBalancer and waits until each is
// gone. The service controller of the cloud deletes the load balancer of a Service, with
// its target groups and network interfaces, before it lets the Service go. Envoy Gateway
// can leave the Service of the gateway behind when Helm removes its controller first.
func (c *Client) DeleteLoadBalancers(ctx context.Context, timeout time.Duration,
	log io.Writer) error {
	services, err := c.loadBalancers(ctx)
	if err != nil {
		return err
	}
	if len(services) == 0 {
		fmt.Fprintln(log, "No Service of type LoadBalancer is left.")
		return nil
	}
	names := []string{}
	for _, s := range services {
		path := "/api/v1/namespaces/" + s.Metadata.Namespace + "/services/" + s.Metadata.Name
		if err := c.remove(ctx, path); err != nil {
			return fmt.Errorf("delete the Service %s: %w", s, err)
		}
		names = append(names, s.String())
	}
	fmt.Fprintf(log, "Deleted the Services of type LoadBalancer %s. Waiting until the cloud "+
		"removed their load balancers.\n", strings.Join(names, ", "))
	var left []service
	err = c.wait(ctx, timeout, func() (bool, error) {
		var err error
		left, err = c.loadBalancers(ctx)
		return len(left) == 0, err
	})
	if errors.Is(err, errTimeout) {
		names = names[:0]
		for _, s := range left {
			names = append(names, s.String())
		}
		return fmt.Errorf("after %s, the Services %s are still there: the service controller "+
			"of the cloud did not remove their load balancers, and they stay in the account "+
			"when the cluster goes. The events of each Service say why", timeout,
			strings.Join(names, ", "))
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(log, "The load balancers of the Services are gone.")
	return nil
}

type persistentVolume struct {
	Metadata objectMeta `json:"metadata"`
	Spec     struct {
		ReclaimPolicy string `json:"persistentVolumeReclaimPolicy"`
		ClaimRef      *struct {
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
		} `json:"claimRef"`
	} `json:"spec"`
	Status struct {
		Phase   string `json:"phase"`
		Message string `json:"message"`
	} `json:"status"`
}

func (v persistentVolume) String() string {
	text := v.Metadata.Name + " (" + v.Status.Phase
	if v.Spec.ClaimRef != nil {
		text += ", claim " + v.Spec.ClaimRef.Namespace + "/" + v.Spec.ClaimRef.Name
	}
	if v.Status.Message != "" {
		text += ": " + v.Status.Message
	}
	return text + ")"
}

// releasedVolumes lists the volumes with the reclaim policy Delete whose claim is gone. The
// CSI driver deletes each one in the cloud, an EFS access point on AWS, and then the
// PersistentVolume. A volume with the policy Retain stays; it holds no cloud resource of
// its own on the targets of S.R.C.
func (c *Client) releasedVolumes(ctx context.Context) ([]persistentVolume, error) {
	volumes, err := list[persistentVolume](ctx, c, "/api/v1/persistentvolumes")
	if err != nil {
		return nil, fmt.Errorf("list the PersistentVolumes: %w", err)
	}
	released := []persistentVolume{}
	for _, v := range volumes {
		if v.Spec.ReclaimPolicy != "Delete" {
			continue
		}
		gone, err := c.claimGone(ctx, v)
		if err != nil {
			return nil, err
		}
		if gone {
			released = append(released, v)
		}
	}
	return released, nil
}

// claimGone reports whether the claim of a volume is gone: the volume is Released or
// Failed, or its claim no longer exists while the volume still says Bound.
func (c *Client) claimGone(ctx context.Context, v persistentVolume) (bool, error) {
	switch v.Status.Phase {
	case "Released", "Failed":
		return true, nil
	case "Bound":
	default:
		return false, nil
	}
	if v.Spec.ClaimRef == nil {
		return false, nil
	}
	path := "/api/v1/namespaces/" + v.Spec.ClaimRef.Namespace + "/persistentvolumeclaims/" +
		v.Spec.ClaimRef.Name
	err := c.get(ctx, path, &struct{}{})
	if errors.Is(err, errNotFound) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the claim of the volume %s: %w", v.Metadata.Name, err)
	}
	return false, nil
}

// WaitVolumes waits until each volume with the reclaim policy Delete whose claim is gone is
// deleted. The CSI driver needs the file system, its mount targets and the cluster to
// delete the cloud volume, so the layers that hold them wait for this.
func (c *Client) WaitVolumes(ctx context.Context, timeout time.Duration, log io.Writer) error {
	var left []persistentVolume
	err := c.wait(ctx, timeout, func() (bool, error) {
		var err error
		left, err = c.releasedVolumes(ctx)
		return len(left) == 0, err
	})
	if errors.Is(err, errTimeout) {
		names := []string{}
		for _, v := range left {
			names = append(names, v.String())
		}
		return fmt.Errorf("after %s, the CSI driver has not deleted the volumes %s: their "+
			"cloud volumes would stay when the file system and the cluster go", timeout,
			strings.Join(names, "; "))
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(log, "No released volume waits for its deletion.")
	return nil
}
