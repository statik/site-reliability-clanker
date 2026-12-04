// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it } from "vitest";
import type { LayerPreview, Plan, PlanFacts } from "@/api/types";
import { Changes } from "@/pages/workitem/Changes";
// The facts that planfacts.Parse reads from real plans of OpenTofu. A Go test keeps this
// file equal to the output of Parse, so these tests read the action names of the core.
import realFacts from "@planfacts/facts.json";

function plan(facts: Partial<PlanFacts>): Plan {
  return {
    id: 1, work_item: "WI-0001", layer: "50-app", commit: "c0ffee", plan_sha256: "abc",
    facts: { add: 0, change: 1, destroy: 0, replace: 0, resources: [], outputs: [], ...facts },
    policy: { tier: "T2", rule: "app-upgrade", reasons: [], create_only: false },
    superseded: false, created_at: "then",
  };
}

function textOf(plans: Plan[], deferred: string[] = [], previews: LayerPreview[] = []): string {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  const host = document.createElement("div");
  act(() => createRoot(host).render(
    <Changes plans={plans} deferred={deferred} previews={previews} />));
  return host.textContent ?? "";
}

it("shows a warning of the plan before the resources", () => {
  const warning = "This plan lowers harbor_release from 3.6.0 to 3.4.0 across release 3.5.0";
  const text = textOf([plan({ warnings: [warning] })]);
  expect(text).toContain("Read this before you decide.");
  expect(text).toContain(`Layer 50-app: ${warning}`);
});

it("shows no warning callout for a plan without warnings", () => {
  expect(textOf([plan({})])).not.toContain("Read this before you decide.");
});

it("shows the refusals of the plan guard first", () => {
  const refused = plan({});
  refused.policy.refusals = [{ rule: "import", address: "aws_s3_bucket.adopted",
    text: "aws_s3_bucket.adopted: the plan imports an existing resource" }];
  const text = textOf([refused]);
  expect(text).toContain("The plan guard refused this plan");
  expect(text).toContain("Layer 50-app: aws_s3_bucket.adopted: the plan imports an existing");
  expect(text.indexOf("The plan guard refused")).toBeLessThan(text.indexOf("Nothing is destroyed"));
});

it("shows no refusal for a plan that the plan guard accepts", () => {
  expect(textOf([plan({})])).not.toContain("The plan guard refused");
});

const REFUSED = "This apply would be refused: ec2:CreateVpc on " +
  "arn:aws:ec2:eu-west-1:111122223333:vpc/* by a service control policy of the organization";

it("shows the calls that the IAM simulator refuses, and that approving stays possible", () => {
  const network = plan({ add: 1, change: 0 });
  network.layer = "10-network";
  network.rehearsal = { role: "applier-10-network", calls: 4,
    refusals: [{ action: "ec2:CreateVpc", resource: "arn:aws:ec2:eu-west-1:111122223333:vpc/*",
      by: "a service control policy of the organization", text: REFUSED }] };
  const text = textOf([network]);
  expect(text).toContain("The IAM simulator refuses calls of this apply.");
  expect(text).toContain(`Layer 10-network: ${REFUSED}`);
  expect(text).toContain("You can still approve");
  expect(text).not.toContain("not rehearsed in full");
});

it("says what the rehearsal could not check", () => {
  const cluster = plan({});
  cluster.layer = "20-cluster";
  cluster.rehearsal = { role: "applier-20-cluster", calls: 2, unchecked: ["aws_eks_pod_identity"],
    error: "IAM did not answer for 1 of the calls: Throttling: Rate exceeded" };
  const text = textOf([cluster]);
  expect(text).toContain("The permissions of this apply were not rehearsed in full.");
  expect(text).toContain("Layer 20-cluster: The permission table has no entry for " +
    "aws_eks_pod_identity");
  expect(text).toContain("Not rehearsed in full: IAM did not answer for 1 of the calls");
  expect(text).not.toContain("The IAM simulator refuses");
});

it("says which calls the table only guesses", () => {
  const cluster = plan({});
  cluster.layer = "20-cluster";
  cluster.rehearsal = { role: "applier-20-cluster", calls: 2,
    guessed: ["eks:CreateNodegroup", "eks:TagResource"] };
  const text = textOf([cluster]);
  expect(text).toContain("The permissions of this apply were not rehearsed in full.");
  expect(text).toContain("Layer 20-cluster: The table only guesses the ARN on which AWS tests " +
    "eks:CreateNodegroup, eks:TagResource");
});

it("shows nothing of a rehearsal for a plan without one", () => {
  const text = textOf([plan({})]);
  expect(text).not.toContain("IAM simulator");
  expect(text).not.toContain("rehearsed");
});

it("names a plan that records outputs and changes no resource", () => {
  const network = plan({ change: 0, outputs: ["network_id", "private_subnet_ids"] });
  network.layer = "10-network";
  const text = textOf([network]);
  expect(text).toContain(
    "Layer 10-network: No resource changes. Records outputs for the layers above");
  expect(text).toContain("network_id");
  expect(text).toContain("private_subnet_ids");
  expect(text).not.toContain("0 to create");
});

it("keeps the counts of a plan that changes a resource and an output", () => {
  const text = textOf([plan({ add: 2, change: 0, outputs: ["cluster_name"] })]);
  expect(text).toContain("Layer 50-app: 2 to create, 0 to change, 0 to destroy, 0 to replace");
  expect(text).toContain("Outputs that change: cluster_name");
  expect(text).not.toContain("No resource changes");
});

const clusterPreview: LayerPreview = {
  layer: "20-cluster",
  resources: [
    { address: "module.cluster.aws_eks_cluster.this", type: "aws_eks_cluster",
      size: "EKS cluster, standard support", weekly_usd: 16.8 },
    { address: "module.cluster.aws_eks_node_group.default", type: "aws_eks_node_group",
      size: "2 × t4g.medium", weekly_usd: 11.2896 },
    { address: "module.cluster.aws_eks_access_entry.this", type: "aws_eks_access_entry",
      note: "The number of instances depends on for_each = var.access_entries" },
  ],
  weekly_usd: 28.0896,
  price_region: "US West (Oregon)",
  prices_checked: "2026-11-18",
};

it("shows the refusals of the rehearsal of a layer planned at apply time", () => {
  const preview: LayerPreview = { ...clusterPreview, rehearsal: { role: "applier-20-cluster",
    calls: 9, refusals: [{ action: "eks:CreateCluster", resource: "*", by: "a policy",
      text: "This apply would be refused: eks:CreateCluster on * by a policy" }],
    unchecked: ["aws_eks_pod_identity"] } };
  const text = textOf([], ["20-cluster"], [preview]);
  expect(text).toContain("The IAM simulator refuses calls of this apply.");
  expect(text).toContain("Layer 20-cluster (planned at apply time): This apply would be " +
    "refused: eks:CreateCluster");
  expect(text).toContain("Layer 20-cluster (planned at apply time): The permission table has " +
    "no entry for aws_eks_pod_identity");
});

it("shows the resources and the price of a layer planned at apply time", () => {
  const text = textOf([], ["20-cluster"], [clusterPreview]);
  expect(text).toContain(
    "Layer 20-cluster: planned at apply time. Priced resources: about 28.09 USD a week");
  expect(text).toContain("Its plan must only create resources.");
  expect(text).toContain("Its permissions are rehearsed here for the creates of the list below");
  expect(text).toContain("module.cluster.aws_eks_node_group.default");
  expect(text).toContain("aws_eks_access_entry");
  expect(text).toContain("About 11.29 USD for 2 × t4g.medium");
  expect(text).toContain("The number of instances depends on for_each = var.access_entries");
  expect(text).toContain("No price");
  expect(text).toContain("list prices of US West (Oregon), read on 2026-11-18");
  expect(text).toContain("A resource without a price is not in the estimate.");
});

it("gives no estimate for a layer without a priced resource", () => {
  const unpriced: LayerPreview = { ...clusterPreview, layer: "40-platform", weekly_usd: 0,
    resources: [{ address: "module.platform.helm_release.gateway", type: "helm_release" }] };
  const text = textOf([], ["40-platform"], [unpriced]);
  expect(text).toContain("Layer 40-platform: planned at apply time");
  expect(text).not.toContain("Priced resources");
  expect(text).toContain("there is no estimate");
});

it("says why a layer planned at apply time has no preview", () => {
  const failed: LayerPreview = { ...clusterPreview, resources: [], weekly_usd: 0,
    error: "parse platform/stacks/aws/20-cluster/main.tf: Unclosed configuration block" };
  const text = textOf([], ["20-cluster"], [failed]);
  expect(text).toContain("No preview of this layer.");
  expect(text).toContain("Unclosed configuration block");
  expect(text).toContain("Its plan must only create resources.");
});

it("keeps the create-only explanation for a layer without a preview", () => {
  const text = textOf([], ["30-data"], []);
  expect(text).toContain("Layer 30-data: planned at apply time");
  expect(text).toContain("Its plan must only create resources.");
});

function realPlan(fixture: keyof typeof realFacts): Plan {
  const base = plan({});
  base.layer = "30-data";
  base.facts = realFacts[fixture] as PlanFacts;
  return base;
}

function render(plans: Plan[]): HTMLElement {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  const host = document.createElement("div");
  act(() => createRoot(host).render(<Changes plans={plans} deferred={[]} previews={[]} />));
  return host;
}

function tags(host: HTMLElement, color: string): string[] {
  return [...host.querySelectorAll(`.cds--tag--${color}`)].map((tag) => tag.textContent ?? "");
}

// Issue 172: the page said that nothing is destroyed for a plan that only destroys.
it("names the resource of a real plan that only destroys", () => {
  const host = render([realPlan("destroy-only")]);
  const text = host.textContent ?? "";
  expect(text).toContain("1 resource is destroyed or replaced.");
  expect(text).toContain("Destroy terraform_data.destroyed in layer 30-data");
  expect(text).not.toContain("Nothing is destroyed or replaced.");
  expect(text).toContain("The plan destroys it");
  expect(tags(host, "red")).toEqual(["Destroy"]);
});

it("shows each action of a real plan with its own tag", () => {
  const host = render([realPlan("every-action")]);
  const text = host.textContent ?? "";
  expect(text).toContain("3 resources are destroyed or replaced.");
  expect(text).toContain("Destroy terraform_data.destroyed in layer 30-data");
  expect(text).toContain("Replace terraform_data.replaced in layer 30-data");
  expect(text).toContain("Replace terraform_data.replaced_first in layer 30-data");
  expect(text).toContain("Layer 30-data: 1 to create, 1 to change, 1 to destroy, 2 to replace");
  expect(tags(host, "green")).toEqual(["Create"]);
  expect(tags(host, "blue")).toEqual(["Change"]);
  expect(tags(host, "red")).toEqual(["Destroy"]);
  expect(tags(host, "magenta")).toEqual(["Replace", "Replace"]);
  expect(tags(host, "gray")).toEqual([]);
});
