/**
 * Writes a count with the noun in the singular for 1 and in the plural for each other count:
 * "1 work item", "0 work items", "2 work items".
 *
 * @param plural The plural of the noun, when it is not the singular with an "s".
 */
export function counted(count: number, singular: string, plural = `${singular}s`): string {
  return `${count} ${count === 1 ? singular : plural}`;
}

/** Says how many work items wait for a decision, with the verb that agrees with the count. */
export function waitingText(count: number): string {
  return `${counted(count, "work item")} ${count === 1 ? "waits" : "wait"} for a decision`;
}

/** The states in which a work item waits for a decision of a person, as on the server. */
const WAITING_STATES = ["AwaitingApproval", "NeedsHuman"];

/**
 * Reports whether a work item waits for a decision of a person: a change that waits for
 * approval, or an incident that needs a human.
 */
export function waitsForDecision(item: { state: string }): boolean {
  return WAITING_STATES.includes(item.state);
}
