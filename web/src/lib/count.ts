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
