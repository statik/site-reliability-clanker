package teardown_test

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/teardown/kubetest"
)

const gp2Path = "/apis/storage.k8s.io/v1/storageclasses/gp2"

func TestTheGP2ClassOfEKSGoesWhenNothingNamesIt(t *testing.T) {
	s, c := start(t)
	s.Add(kubetest.StorageClass("gp2", "kubernetes.io/aws-ebs"))
	s.Add(kubetest.StorageClass("efs-rwx", "efs.csi.aws.com"))
	s.Add(kubetest.WithClass("efs-rwx")(kubetest.Volume("pvc-1", "Delete", "Bound", namespace,
		claimName)))
	s.Add(kubetest.WithClass("efs-rwx")(kubetest.Claim(namespace, claimName, nil)))
	var out bytes.Buffer
	if err := c.RemoveEKSDefaultClass(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(s.Requests(), "DELETE "+gp2Path) {
		t.Errorf("requests = %q, want the DELETE of gp2", s.Requests())
	}
	if slices.Contains(s.Requests(), "DELETE /apis/storage.k8s.io/v1/storageclasses/efs-rwx") {
		t.Error("the class efs-rwx was deleted")
	}
	if !strings.Contains(out.String(), "Deleted the StorageClass gp2 of EKS") {
		t.Errorf("output = %q", out.String())
	}
}

func TestTheGP2ClassStaysWhenAVolumeOrAClaimNamesIt(t *testing.T) {
	gp2 := kubetest.WithClass("gp2")
	volumePath, volume := gp2(kubetest.Volume("pvc-9", "Delete", "Bound", "apps", "data"))
	claimPath, claimObject := gp2(kubetest.Claim("apps", "data", nil))
	for _, user := range []struct {
		path   string
		object map[string]any
		want   string
	}{
		{volumePath, volume, "volume pvc-9"},
		{claimPath, claimObject, "claim apps/data"},
	} {
		t.Run(user.want, func(t *testing.T) {
			s, c := start(t)
			s.Add(kubetest.StorageClass("gp2", "kubernetes.io/aws-ebs"))
			s.Add(user.path, user.object)
			var out bytes.Buffer
			if err := c.RemoveEKSDefaultClass(context.Background(), &out); err != nil {
				t.Fatal(err)
			}
			if !s.Has(gp2Path) || slices.Contains(s.Requests(), "DELETE "+gp2Path) {
				t.Error("the class gp2 was deleted while something named it")
			}
			want := "The StorageClass gp2 stays, because these name it: " + user.want + "."
			if !strings.Contains(out.String(), want) {
				t.Errorf("output = %q, want %q", out.String(), want)
			}
		})
	}
}

func TestAGP2ClassThatEKSDidNotMakeStays(t *testing.T) {
	s, c := start(t)
	s.Add(kubetest.StorageClass("gp2", "ebs.csi.aws.com"))
	var out bytes.Buffer
	if err := c.RemoveEKSDefaultClass(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(s.Requests(), "DELETE "+gp2Path) {
		t.Error("a class gp2 of another provisioner was deleted")
	}
	if !strings.Contains(out.String(), "its provisioner is ebs.csi.aws.com") {
		t.Errorf("output = %q", out.String())
	}
}

func TestAClusterWithoutTheGP2ClassNeedsNothing(t *testing.T) {
	s, c := start(t)
	var out bytes.Buffer
	if err := c.RemoveEKSDefaultClass(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	if got := s.Requests(); !slices.Equal(got, []string{"GET " + gp2Path}) {
		t.Errorf("requests = %q, want only the read of gp2", got)
	}
	if !strings.Contains(out.String(), "has no StorageClass gp2") {
		t.Errorf("output = %q", out.String())
	}
}

func TestARefusedReadOfTheClassIsAnError(t *testing.T) {
	s, c := start(t)
	s.Token = "another-token"
	err := c.RemoveEKSDefaultClass(context.Background(), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "read the StorageClass gp2") {
		t.Fatalf("error = %v, want the refused read", err)
	}
}
