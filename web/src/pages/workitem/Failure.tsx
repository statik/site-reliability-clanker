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
 * Why the last plan or apply of a failed work item failed. When the cloud denied access, the
 * core read the reason of each denial (the action, the deciding policy and statement, and
 * the context keys), and they come before the raw error.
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
  const error = event.data?.["error"];
  return (
    <Tile className="app-stack-tight">
      <p className="app-label">{event.summary}, {formatTime(event.ts)}</p>
      {denials.length > 0 && (
        <>
          <p className="app-prose">The cloud denied access. Why, for each denial:</p>
          {denials.map((denial, index) => (
            <CodeSnippet key={denial} type="multi" feedback="Copied" className="app-full"
              aria-label={`Reason of denial ${index + 1}`} maxCollapsedNumberOfRows={24}>
              {denial}
            </CodeSnippet>
          ))}
        </>
      )}
      {typeof error === "string" && error !== "" && (
        <CodeSnippet type="multi" feedback="Copied" className="app-full"
          aria-label="Error of the job" maxCollapsedNumberOfRows={8}>
          {error}
        </CodeSnippet>
      )}
    </Tile>
  );
}
