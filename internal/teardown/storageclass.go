package teardown

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
)

// EKS makes the StorageClass gp2 in each cluster, with the in-tree provisioner
// kubernetes.io/aws-ebs. Kubernetes 1.27 and later send that provisioner to the EBS CSI
// driver, which the clusters of S.R.C. do not have, and every pack keeps its data on EFS. The
// layer 30-data on AWS removes the class, so that no claim asks for a gp2 volume when a
// cluster gets an EBS driver (#398).
const (
	EKSDefaultClass       = "gp2"
	eksDefaultProvisioner = "kubernetes.io/aws-ebs"
	storageClassPath      = "/apis/storage.k8s.io/v1/storageclasses/"
)

// RemoveEKSDefaultClass deletes the StorageClass gp2 that EKS made. It keeps a class of that
// name with another provisioner, which EKS did not make, and a class that a volume or a
// claim names. A cluster without the class is no error, so the step can run again.
func (c *Client) RemoveEKSDefaultClass(ctx context.Context, out io.Writer) error {
	var class struct {
		Provisioner string `json:"provisioner"`
	}
	err := c.get(ctx, storageClassPath+EKSDefaultClass, &class)
	if errors.Is(err, errNotFound) {
		fmt.Fprintf(out, "The cluster has no StorageClass %s.\n", EKSDefaultClass)
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the StorageClass %s: %w", EKSDefaultClass, err)
	}
	if class.Provisioner != eksDefaultProvisioner {
		fmt.Fprintf(out, "The StorageClass %s stays: its provisioner is %s, not %s of EKS.\n",
			EKSDefaultClass, class.Provisioner, eksDefaultProvisioner)
		return nil
	}
	users, err := c.classUsers(ctx, EKSDefaultClass)
	if err != nil {
		return err
	}
	if len(users) > 0 {
		fmt.Fprintf(out, "The StorageClass %s stays, because these name it: %s.\n",
			EKSDefaultClass, strings.Join(users, ", "))
		return nil
	}
	if err := c.remove(ctx, storageClassPath+EKSDefaultClass); err != nil {
		return fmt.Errorf("delete the StorageClass %s: %w", EKSDefaultClass, err)
	}
	fmt.Fprintf(out, "Deleted the StorageClass %s of EKS (%s): no volume and no claim "+
		"named it.\n", EKSDefaultClass, eksDefaultProvisioner)
	return nil
}

// classUsers names each volume and each claim of every namespace whose storageClassName
// is the class.
func (c *Client) classUsers(ctx context.Context, class string) ([]string, error) {
	users := []string{}
	for _, collection := range []struct{ kind, path string }{
		{"volume", "/api/v1/persistentvolumes"}, {"claim", "/api/v1/persistentvolumeclaims"},
	} {
		var list struct {
			Items []struct {
				Metadata struct {
					Name      string `json:"name"`
					Namespace string `json:"namespace"`
				} `json:"metadata"`
				Spec struct {
					StorageClassName string `json:"storageClassName"`
				} `json:"spec"`
			} `json:"items"`
		}
		if err := c.get(ctx, collection.path, &list); err != nil {
			return nil, fmt.Errorf("list the %ss of the cluster: %w", collection.kind, err)
		}
		for _, item := range list.Items {
			if item.Spec.StorageClassName == class {
				name := strings.TrimPrefix(item.Metadata.Namespace+"/"+item.Metadata.Name, "/")
				users = append(users, collection.kind+" "+name)
			}
		}
	}
	return users, nil
}
