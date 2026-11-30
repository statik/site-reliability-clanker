// Walk through the setup wizard for the local target in a real browser.
// Usage: node scripts/setup-wizard-check.mjs <wizard address with token> [screenshot directory]
// Start the wizard first: clanker setup --no-browser
// The script stops at the hand-over page. It does not approve anything. On a machine that it
// sets up for the first time, it waits for the plan of the first deployment and checks that
// one approver suffices, the default of the wizard.
// The control plane starts with the key in OPENROUTER_API_KEY. With no key in the environment
// the walk types a key that is not real, and the control plane that it starts cannot reach a model.
import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import { chromium } from "playwright";

const address = process.argv[2];
const shots = process.argv[3];
if (address === undefined || !address.includes("token=")) {
  console.error("usage: node scripts/setup-wizard-check.mjs <wizard address with token> [screenshot directory]");
  process.exit(2);
}
if (shots !== undefined) await mkdir(shots, { recursive: true });

const browser = await chromium.launch();
const page = await browser.newPage({ viewport: { width: 1280, height: 860 } });
const problems = [];
page.on("console", (message) => {
  if (message.type() === "error") problems.push(`console error: ${message.text()}`);
});
page.on("pageerror", (error) => problems.push(`page error: ${error.message}`));
page.on("request", (request) => {
  const host = new URL(request.url()).hostname;
  if (host !== "127.0.0.1" && host !== "localhost") problems.push(`request to another host: ${request.url()}`);
});

let count = 0;
const shoot = async (name) => {
  count += 1;
  if (shots !== undefined) await page.screenshot({ path: join(shots, `${count}-${name}.png`), fullPage: true });
};
const heading = (text) => page.getByRole("heading", { level: 1, name: text }).waitFor({ timeout: 15000 });
const press = (name) => page.getByRole("button", { name, exact: true }).click();

await page.goto(address);
if (new URL(page.url()).search !== "") problems.push("the token stayed in the address bar");
await page.getByRole("heading", { level: 1 }).first().waitFor({ timeout: 15000 });
const first = await page.getByRole("heading", { level: 1 }).first().textContent();
if (first === "Where do you want S.R.C. to run?") {
  await shoot("target");
  await page.getByText("This machine", { exact: true }).click();
  await page.getByLabel("Your name").fill("Sam Lee");
  const approvers = page.getByRole("radiogroup", { name: "People who must approve a high-risk (T3) change" });
  if (!(await approvers.getByRole("radio", { name: /^1 person/ }).isChecked())) {
    problems.push("one approver of a high-risk change is not the default on this machine");
  }
  await press("Continue");

  await heading(/This machine is ready|needs a few things/);
  await shoot("checks");
  await press("Continue");

  // Each choice of the language model, one after the other. The last one stays.
  const model = "Choose the language model of S.R.C.";
  const review = "This is what the wizard will create.";
  const choose = (name) => page.getByRole("radio", { name }).check({ force: true });
  const reviewShows = async (name) => {
    await heading(review);
    const shown = await page.locator(".facts dd").first().textContent();
    if (shown !== name) problems.push(`the review shows the model "${shown}", want "${name}"`);
  };
  await heading(model);
  await shoot("model");
  await choose(/^A model on this machine/);
  await page.getByRole("heading", { level: 2, name: "What the model on this machine needs" }).waitFor();
  await shoot("model-local");
  // The walk does not download 18 GB. It uses the model only when Ollama already holds it.
  if (await page.getByRole("button", { name: "Use this model and continue", exact: true }).count() === 1) {
    await press("Use this model and continue");
    await reviewShows("A model on this machine");
    await press("Back");
    await heading(model);
  } else {
    console.log("setup wizard: the model is not on this machine; the walk skips this choice");
  }

  if (await page.getByRole("radio").count() !== 2) problems.push("the step does not have two choices");
  await choose(/^A hosted key/);
  await page.getByLabel("OpenRouter API key")
    .fill(process.env.OPENROUTER_API_KEY ?? "sk-or-v1-0000000000000000000000-walk");
  await shoot("model-hosted");
  await press("Save the key and continue");
  await reviewShows("A hosted key");

  await heading("This is what the wizard will create.");
  await shoot("review");
  await press("Start the control plane");
} else {
  // This machine was set up before, so the wizard opens on its last page.
  await heading("The control plane does not answer here.");
  await shoot("set-up-before");
  await press("Start the control plane");
}

await heading("The control plane runs. It is yours now.").catch(async (error) => {
  await shoot("create-failed");
  throw error;
});
await shoot("handover");
const link = await page.getByRole("link", { name: "Open the first approval" }).getAttribute("href");
const api = link.replace("/approvals", "/api/v1/work-items");
const answer = await fetch(api);
if (!answer.ok) problems.push(`the dashboard behind the hand-over link answered ${answer.status}`);
// The first deployment is tier T3. With the default of the wizard it waits for one approver.
// The walk waits up to 10 minutes for the plan, and approves nothing. A machine that was set
// up before keeps the number of its first start.
const waitingDeployment = async () => {
  for (let tries = 0; tries < 120; tries += 1) {
    const items = await (await fetch(api)).json();
    const waiting = items.find((item) => item.state === "AwaitingApproval");
    if (waiting !== undefined) return waiting;
    await new Promise((resolve) => setTimeout(resolve, 5000));
  }
  return undefined;
};
if (first === "Where do you want S.R.C. to run?" && answer.ok) {
  const deployment = await waitingDeployment();
  const needed = deployment === undefined ? undefined
    : (await (await fetch(`${api}/${deployment.id}`)).json()).approvers_required;
  if (deployment === undefined) {
    problems.push("the first deployment did not wait for approval within 10 minutes");
  } else if (deployment.tier !== "T3" || needed !== 1) {
    problems.push(`${deployment.id} is tier ${deployment.tier} and needs ${needed} approvers, want T3 and 1`);
  }
}
await browser.close();

if (problems.length > 0) {
  console.error(`setup wizard: ${problems.length} problems\n  - ${problems.join("\n  - ")}`);
  process.exit(1);
}
console.log(`setup wizard: the local path works; the hand-over link is ${link}`);
