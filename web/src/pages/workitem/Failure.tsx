import { CodeSnippet, Tile } from "@carbon/react";
import type { AuditEvent, WorkItem } from "@/api/types";
import { formatTime } from "@/lib/time";

const FAILED_JOBS = ["plan.failed", "apply.failed"];

function texts(value: unknown): string[] {
  return Array.isArray(value)
    ? value.filter((entry): entry is string => typeof entry === "string")
    : [];
}

/**
 * Why the cloud denied access to the last plan or apply of a failed work item: the reason of
 * each denial that the core read (the action, the deciding policy and statement, and the
 * context keys), then the raw error. A failure without denials shows nothing here; its job
 * log has the error.
 */
export function Failure({ item, events }: { item: WorkItem; events: AuditEvent[] }) {
  if (item.state !== "Failed") {
    return null;
  }
  const event = events.findLast((candidate) => FAILED_JOBS.includes(candidate.type));
  if (event === undefined) {
    return null;
  }
  const denials = texts(event.data?.["denials"]);
  if (denials.length === 0) {
    return null;
  }
  const error = event.data?.["error"];
  return (
    <Tile className="app-stack-tight">
      <p className="app-label">{event.summary}, {formatTime(event.ts)}</p>
      <p className="app-prose">The cloud denied access. Why, for each denial:</p>
      {denials.map((denial, index) => (
        <CodeSnippet key={denial} type="multi" feedback="Copied" className="app-full"
          aria-label={`Reason of denial ${index + 1}`} maxCollapsedNumberOfRows={24}>
          {denial}
        </CodeSnippet>
      ))}
      {typeof error === "string" && error !== "" && (
        <CodeSnippet type="multi" feedback="Copied" className="app-full"
          aria-label="Error of the job" maxCollapsedNumberOfRows={8}>
          {error}
        </CodeSnippet>
      )}
    </Tile>
  );
}
