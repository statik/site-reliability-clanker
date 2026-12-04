import type { ComponentType } from "react";
import {
  Accordion,
  AccordionItem,
  InlineNotification,
  ListItem,
  StructuredListBody,
  StructuredListCell,
  StructuredListHead,
  StructuredListRow,
  StructuredListWrapper,
  Tile,
  UnorderedList,
} from "@carbon/react";
import { Add, Edit, Renew, TrashCan, View } from "@carbon/icons-react";
import type {
  LayerPreview,
  Plan,
  PlanAction,
  PreviewResource,
  Rehearsal,
  ResourceChange,
} from "@/api/types";
import { IconTag } from "@/components/status";
import { ScrollRegion } from "@/components/common";

type TagType = "green" | "blue" | "red" | "magenta" | "gray";

interface ActionLook {
  type: TagType;
  icon: ComponentType;
  label: string;
}

const ACTIONS: Record<PlanAction, ActionLook> = {
  create: { type: "green", icon: Add, label: "Create" },
  update: { type: "blue", icon: Edit, label: "Change" },
  destroy: { type: "red", icon: TrashCan, label: "Destroy" },
  replace: { type: "magenta", icon: Renew, label: "Replace" },
};

/** The look of an action. A name that this dashboard does not know shows as it is. */
function lookOf(action: PlanAction): ActionLook {
  const look: ActionLook | undefined = ACTIONS[action];
  return look ?? { type: "gray", icon: View, label: action };
}

function ActionTag({ action }: { action: PlanAction }) {
  const look = lookOf(action);
  return <IconTag type={look.type} icon={look.icon} size="sm">{look.label}</IconTag>;
}

/** Destroys and replacements lose the resource, with its data. */
function isDestructive(action: PlanAction): boolean {
  return action === "destroy" || action === "replace";
}

/** The text of a resource whose plan shows no attribute change. */
const NO_DETAILS: Record<PlanAction, string> = {
  create: "New resource",
  update: "No attribute change shows in the plan",
  destroy: "The plan destroys it",
  replace: "The plan destroys it and creates it again",
};

function countsText(plan: Plan): string {
  const { add, change, destroy, replace } = plan.facts;
  return `${add} to create, ${change} to change, ${destroy} to destroy, ${replace} to replace`;
}

/** A plan that changes outputs and no resource, as layer 10-network on a network that
 *  exists: it records outputs that the layers above read. */
function isOutputOnly(plan: Plan): boolean {
  const { add, change, destroy, replace } = plan.facts;
  return add + change + destroy + replace === 0 && (plan.facts.outputs ?? []).length > 0;
}

function planTitle(plan: Plan): string {
  if (isOutputOnly(plan)) {
    return `Layer ${plan.layer}: No resource changes. Records outputs for the layers above`;
  }
  return `Layer ${plan.layer}: ${countsText(plan)}`;
}

function PlanBody({ plan }: { plan: Plan }) {
  const outputs = plan.facts.outputs ?? [];
  if (isOutputOnly(plan)) {
    return (
      <>
        <p>The outputs that it records:</p>
        <UnorderedList>
          {outputs.map((output) => (
            <ListItem key={output}><span className="app-mono">{output}</span></ListItem>
          ))}
        </UnorderedList>
      </>
    );
  }
  return (
    <>
      <ResourceList resources={plan.facts.resources ?? []} />
      {outputs.length > 0 && (
        <p className="app-label">Outputs that change: {outputs.join(", ")}</p>
      )}
    </>
  );
}

function ResourceList({ resources }: { resources: ResourceChange[] }) {
  return (
    <ScrollRegion label="Resources in this plan">
      <StructuredListWrapper isCondensed aria-label="Resources in this plan">
        <StructuredListHead>
          <StructuredListRow head>
            <StructuredListCell head>Action</StructuredListCell>
            <StructuredListCell head>Resource</StructuredListCell>
            <StructuredListCell head>What changes</StructuredListCell>
          </StructuredListRow>
        </StructuredListHead>
        <StructuredListBody>
          {resources.map((resource) => (
            <StructuredListRow key={resource.address}>
              <StructuredListCell><ActionTag action={resource.action} /></StructuredListCell>
              <StructuredListCell>
                <span className="app-mono">{resource.address}</span>
              </StructuredListCell>
              <StructuredListCell>
                {(resource.details ?? []).length === 0
                  ? NO_DETAILS[resource.action] : (
                    <UnorderedList>
                      {(resource.details ?? []).map((detail) => (
                        <ListItem key={detail}>{detail}</ListItem>
                      ))}
                    </UnorderedList>
                  )}
              </StructuredListCell>
            </StructuredListRow>
          ))}
        </StructuredListBody>
      </StructuredListWrapper>
    </ScrollRegion>
  );
}

function destructiveTitle(count: number): string {
  return count === 1 ? "1 resource is destroyed or replaced."
    : `${count} resources are destroyed or replaced.`;
}

function DestructiveCallout({ plans }: { plans: Plan[] }) {
  const destructive = plans.flatMap((plan) =>
    (plan.facts.resources ?? [])
      .filter((resource) => isDestructive(resource.action))
      .map((resource) => ({ layer: plan.layer, resource })));
  if (destructive.length === 0) {
    return (
      <InlineNotification kind="info" lowContrast hideCloseButton className="app-note"
        title="Nothing is destroyed or replaced."
        subtitle="The saved plans only create or change resources in place." />
    );
  }
  return (
    <InlineNotification kind="warning" lowContrast hideCloseButton className="app-note"
      title={destructiveTitle(destructive.length)}>
      <UnorderedList>
        {destructive.map(({ layer, resource }) => (
          <ListItem key={`${layer}/${resource.address}`}>
            {lookOf(resource.action).label} {resource.address} in layer {layer}
          </ListItem>
        ))}
      </UnorderedList>
    </InlineNotification>
  );
}

function WarningsCallout({ plans }: { plans: Plan[] }) {
  const warnings = plans.flatMap((plan) =>
    (plan.facts.warnings ?? []).map((warning) => ({ layer: plan.layer, warning })));
  if (warnings.length === 0) {
    return null;
  }
  return (
    <InlineNotification kind="warning" lowContrast hideCloseButton className="app-note"
      title="Read this before you decide.">
      <UnorderedList>
        {warnings.map(({ layer, warning }) => (
          <ListItem key={`${layer}/${warning}`}>Layer {layer}: {warning}</ListItem>
        ))}
      </UnorderedList>
    </InlineNotification>
  );
}

/** The refusals of the plan guard. The core does not apply such a plan. */
function RefusalsCallout({ plans }: { plans: Plan[] }) {
  const refusals = plans.flatMap((plan) =>
    (plan.policy.refusals ?? []).map((refusal) => ({ layer: plan.layer, text: refusal.text })));
  if (refusals.length === 0) {
    return null;
  }
  return (
    <InlineNotification kind="error" lowContrast hideCloseButton className="app-note"
      title="The plan guard refused this plan. No approval covers it."
      subtitle="It reaches outside its environment. Reject the work item or request changes.">
      <UnorderedList>
        {refusals.map(({ layer, text }) => (
          <ListItem key={`${layer}/${text}`}>Layer {layer}: {text}</ListItem>
        ))}
      </UnorderedList>
    </InlineNotification>
  );
}

/** A rehearsal with the name of its layer. A layer that is planned at apply time has the
 *  rehearsal of its preview, as if each of its resources is created. */
interface LayerRehearsal {
  layer: string;
  rehearsal: Rehearsal | undefined;
}

function rehearsalsOf(plans: Plan[], previews: LayerPreview[]): LayerRehearsal[] {
  return [
    ...plans.map((plan) => ({ layer: plan.layer, rehearsal: plan.rehearsal })),
    ...previews.map((preview) => ({ layer: `${preview.layer} (planned at apply time)`,
      rehearsal: preview.rehearsal })),
  ];
}

/** The calls of the applies of the plans and of the previews that the IAM simulator refuses,
 *  by layer. */
export function permissionRefusals(plans: Plan[], previews: LayerPreview[] = []):
  { layer: string; text: string }[] {
  return rehearsalsOf(plans, previews).flatMap(({ layer, rehearsal }) =>
    (rehearsal?.refusals ?? []).map((refusal) => ({ layer, text: refusal.text })));
}

/** What the rehearsal of the permissions could not check. */
function rehearsalGaps(plans: Plan[], previews: LayerPreview[]):
  { layer: string; text: string }[] {
  return rehearsalsOf(plans, previews).flatMap(({ layer, rehearsal }) => {
    if (rehearsal === undefined) {
      return [];
    }
    const gaps = (rehearsal.unchecked ?? []).map((type) => ({ layer,
      text: `The permission table has no entry for ${type}, so its calls were not rehearsed.` }));
    if ((rehearsal.guessed ?? []).length > 0) {
      gaps.push({ layer, text: "The table only guesses the ARN on which AWS tests " +
        `${(rehearsal.guessed ?? []).join(", ")}, so the simulator can pass a call that the ` +
        "policies refuse." });
    }
    if (rehearsal.error !== undefined && rehearsal.error !== "") {
      gaps.push({ layer, text: `Not rehearsed in full: ${rehearsal.error}` });
    }
    return gaps;
  });
}

/** The rehearsal of the permissions: the calls of the apply that IAM would refuse. An
 *  approver can still approve; the simulator can be wrong. */
function RehearsalCallout({ plans, previews }: { plans: Plan[]; previews: LayerPreview[] }) {
  const refusals = permissionRefusals(plans, previews);
  const gaps = rehearsalGaps(plans, previews);
  return (
    <>
      {refusals.length > 0 && (
        <InlineNotification kind="warning" lowContrast hideCloseButton className="app-note"
          title="The IAM simulator refuses calls of this apply."
          subtitle={"The apply will likely stop at these calls. You can still approve, " +
            "for example when you know that the simulator is wrong."}>
          <UnorderedList>
            {refusals.map(({ layer, text }) => (
              <ListItem key={`${layer}/${text}`}>Layer {layer}: {text}</ListItem>
            ))}
          </UnorderedList>
        </InlineNotification>
      )}
      {gaps.length > 0 && (
        <InlineNotification kind="info" lowContrast hideCloseButton className="app-note"
          title="The permissions of this apply were not rehearsed in full.">
          <UnorderedList>
            {gaps.map(({ layer, text }) => (
              <ListItem key={`${layer}/${text}`}>Layer {layer}: {text}</ListItem>
            ))}
          </UnorderedList>
        </InlineNotification>
      )}
    </>
  );
}

function money(usd: number): string {
  return usd.toFixed(2);
}

function deferredTitle(layer: string, preview: LayerPreview | undefined): string {
  const title = `Layer ${layer}: planned at apply time`;
  if (preview === undefined || preview.weekly_usd <= 0) {
    return title;
  }
  return `${title}. Priced resources: about ${money(preview.weekly_usd)} USD a week`;
}

function priceText(resource: PreviewResource): string {
  if (resource.weekly_usd === undefined || resource.size === undefined) {
    return "No price";
  }
  return `About ${money(resource.weekly_usd)} USD for ${resource.size}`;
}

function estimateText(preview: LayerPreview): string {
  if (preview.weekly_usd <= 0) {
    return "No resource of this layer has a known price, so there is no estimate.";
  }
  return `The priced resources cost about ${money(preview.weekly_usd)} USD a week, at the ` +
    `list prices of ${preview.price_region}, read on ${preview.prices_checked}, with no tax ` +
    "and no data transfer. A resource without a price is not in the estimate.";
}

function PreviewList({ resources }: { resources: PreviewResource[] }) {
  return (
    <ScrollRegion label="Resources that the configuration declares">
      <StructuredListWrapper isCondensed aria-label="Resources that the configuration declares">
        <StructuredListHead>
          <StructuredListRow head>
            <StructuredListCell head>Type</StructuredListCell>
            <StructuredListCell head>Resource</StructuredListCell>
            <StructuredListCell head>Instances</StructuredListCell>
            <StructuredListCell head>Price of one week</StructuredListCell>
          </StructuredListRow>
        </StructuredListHead>
        <StructuredListBody>
          {resources.map((resource) => (
            <StructuredListRow key={resource.address}>
              <StructuredListCell>
                <span className="app-mono">{resource.type}</span>
              </StructuredListCell>
              <StructuredListCell>
                <span className="app-mono">{resource.address}</span>
              </StructuredListCell>
              <StructuredListCell>{resource.note ?? "1"}</StructuredListCell>
              <StructuredListCell>{priceText(resource)}</StructuredListCell>
            </StructuredListRow>
          ))}
        </StructuredListBody>
      </StructuredListWrapper>
    </ScrollRegion>
  );
}

/** What the configuration of a layer that is planned at apply time declares, with the
 *  estimated price. A work item from before the previews has none. */
function PreviewBody({ preview }: { preview: LayerPreview | undefined }) {
  if (preview === undefined) {
    return null;
  }
  if (preview.error !== undefined && preview.error !== "") {
    return (
      <InlineNotification kind="warning" lowContrast hideCloseButton className="app-note"
        title="No preview of this layer."
        subtitle={`The core could not read its configuration: ${preview.error}`} />
    );
  }
  const resources = preview.resources ?? [];
  if (resources.length === 0) {
    return <p>Its configuration declares no resource.</p>;
  }
  return (
    <>
      <p className="app-label">
        The resources that its configuration declares. This list comes from the code, not
        from a plan.
      </p>
      <PreviewList resources={resources} />
      <p className="app-secondary">{estimateText(preview)}</p>
    </>
  );
}

/** Section 4 of the approval page: what changes, per layer, from the plan itself. */
export function Changes({ plans, deferred, previews }: {
  plans: Plan[];
  deferred: string[];
  previews: LayerPreview[];
}) {
  const current = plans.filter((plan) => !plan.superseded);
  if (current.length === 0 && deferred.length === 0) {
    return <Tile>No plan is saved for this work item, so it changes no managed resource.</Tile>;
  }
  return (
    <div className="app-stack-tight">
      <RefusalsCallout plans={current} />
      <RehearsalCallout plans={current}
        previews={previews.filter((preview) => deferred.includes(preview.layer))} />
      <WarningsCallout plans={current} />
      <DestructiveCallout plans={current} />
      <Accordion align="start">
        {current.map((plan) => (
          <AccordionItem key={plan.id} open={current.length === 1} title={planTitle(plan)}>
            <PlanBody plan={plan} />
          </AccordionItem>
        ))}
        {deferred.map((layer) => {
          const preview = previews.find((candidate) => candidate.layer === layer);
          return (
            <AccordionItem key={layer} title={deferredTitle(layer, preview)}>
              <p>
                This layer depends on outputs of an earlier layer, so it is planned at apply
                time. Its plan must only create resources. If it would change, replace or
                destroy anything, policy refuses it and the apply stops. Its permissions are
                rehearsed here for the creates of the list below, and again when it is
                planned, after the approval.
              </p>
              <PreviewBody preview={preview} />
            </AccordionItem>
          );
        })}
      </Accordion>
    </div>
  );
}
