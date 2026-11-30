// Walk through the setup wizard for AWS in a real browser: the sign-in with the region of the command, the survey of a
// network that another account shares and that no router of this account serves, the test of the path from this
// machine, an access range, Amazon Bedrock as the
// language model, the names and tags, the review with the preflight of the account (Create blocked by a small subnet,
// then Check again), a Create that fails at the image of the core, Create again, a reload, and Remove with the
// summaries of the plans of the home stack. The walk runs against the stand-ins of scripts/fixtures/aws-account for aws, tofu,
// docker, ops, make and pnpm, never against an account. It serves /healthz for the stand-in
// of the load balancer.
// Usage: node scripts/setup-aws-survey-check.mjs <wizard address with token> <fixture log> [screenshot directory]
// Start the wizard first, from the root of the repository, with an empty home and data
// directory and no AWS variables:
//   env -i HOME=<empty directory> PATH="$PWD/web/scripts/fixtures/aws-account:/usr/bin:/bin" \
//     SRC_FIXTURE_LOG=<fixture log> SRC_FIXTURE_STATE=<empty directory> \
//     SRC_FIXTURE_CORE_URL=http://127.0.0.1:7182 SRC_FIXTURE_FAIL="ops image create" \
//     SRC_FIXTURE_SMALL_SUBNET=subnet-0b SRC_FIXTURE_SHARED=1 SRC_FIXTURE_IDP_URL=http://127.0.0.1:7182 \
//     clanker setup --no-browser --region us-west-2 --data <empty directory> --source "$PWD"
import { mkdir, readFile } from "node:fs/promises";
import { createServer } from "node:http";
import { join } from "node:path";
import { chromium } from "playwright";

const [address, fixtureLog, shots] = process.argv.slice(2);
if (address === undefined || !address.includes("token=") || fixtureLog === undefined) {
  console.error("usage: node scripts/setup-aws-survey-check.mjs <wizard address with token> <fixture log> [screenshot directory]");
  process.exit(2);
}
if (shots !== undefined) await mkdir(shots, { recursive: true });

// The private values of the walk. No page, log line or state may show them.
const tagValue = "owner@example.com";
const modelKey = "sk-or-v1-0000000000000000000000-walk";

// The wizard must use the stand-ins. With a real program, the walk stops here.
const token = new URL(address).searchParams.get("token");
const api = async (path) => (await fetch(new URL(path, address), { headers: { "X-Setup-Token": token } })).json();
const checks = await api("/api/checks?target=aws");
for (const name of ["aws", "tofu", "docker", "ops", "make", "pnpm"]) {
  const program = checks.checks.find((check) => check.name === name)?.detail ?? "";
  if (!program.endsWith(`fixtures/aws-account/${name}`)) {
    console.error(`FAILED: the wizard would run "${program}" for ${name}, not the stand-in. Start it with the ` +
      "stand-ins first in PATH.");
    process.exit(1);
  }
}

// The stand-in of the load balancer: the dashboard of the stand-in core answers /healthz, and Keycloak its
// discovery document.
const discovery = "/realms/clanker/.well-known/openid-configuration";
const health = createServer((request, response) => {
  if (request.url === discovery) {
    response.writeHead(200, { "Content-Type": "application/json" })
      .end(JSON.stringify({ issuer: "http://127.0.0.1:7182/realms/clanker" }));
    return;
  }
  response.writeHead(request.url === "/healthz" ? 200 : 404).end();
});
await new Promise((resolve) => health.listen(7182, "127.0.0.1", resolve));

const browser = await chromium.launch();
const page = await browser.newPage({ viewport: { width: 1280, height: 860 } });
const problems = [];
page.on("console", (message) => {
  if (message.type() === "error") problems.push(`console error: ${message.text()}`);
});
page.on("pageerror", (error) => problems.push(`page error: ${error.message}`));
// The regions that the page asks the survey for.
const surveyed = [];
page.on("request", (request) => {
  if (request.url().endsWith("/api/aws/discover")) surveyed.push(JSON.parse(request.postData() ?? "{}").region);
  const host = new URL(request.url()).hostname;
  if (host !== "127.0.0.1" && host !== "localhost") problems.push(`request to another host: ${request.url()}`);
});

let count = 0;
const shoot = async (name) => {
  count += 1;
  if (shots !== undefined) await page.screenshot({ path: join(shots, `${count}-${name}.png`), fullPage: true });
};
const heading = (text, timeout = 15000) => page.getByRole("heading", { level: 1, name: text }).waitFor({ timeout });
const press = (name) => page.getByRole("button", { name, exact: true }).click();
const checkPrivate = (where, text) => {
  for (const value of [tagValue, modelKey, "fixture-admin-password", "fixture-registry-token"]) {
    if (text.includes(value)) problems.push(`${where} shows a private value`);
  }
};

await page.goto(address);
await heading("Where do you want S.R.C. to run?");
await page.getByRole("radio", { name: /Your AWS account/ }).check({ force: true });
// The number of approvers of a high-risk change: 1 unless the person chooses 2.
const approvers = page.getByRole("radiogroup", { name: "People who must approve a high-risk (T3) change" });
if (!(await approvers.getByRole("radio", { name: /^1 person/ }).isChecked())) {
  problems.push("one approver of a high-risk change is not the default on AWS");
}
await approvers.getByRole("radio", { name: /^2 people/ }).check({ force: true });
await shoot("target");
await press("Continue");

await heading("This machine is ready.");
await shoot("checks");
const steps = await page.locator("#steps li").allTextContents();
if (steps.includes("Hand over")) problems.push('the steps for AWS include "Hand over"');
for (const want of ["Names and tags", "Review", "Create", "Done"]) {
  if (!steps.includes(want)) problems.push(`the steps for AWS lack "${want}"`);
}
if (steps.indexOf("Language model") !== steps.indexOf("Network") + 1) {
  problems.push(`the language model does not follow the network on AWS: ${steps.join(", ")}`);
}
await press("Continue");

await heading("Sign in to your AWS account.");
await page.getByLabel("Profile").selectOption("fixture-operator");
// The region of --region is the default of the sign-in (#218).
if (await page.getByLabel("Region").inputValue() !== "us-west-2") {
  problems.push("the sign-in does not show the region of --region: start the wizard with --region us-west-2");
}
await press("Sign in");
await page.getByText("Signed in as").waitFor({ timeout: 30000 });
const signedIn = page.getByRole("alert").filter({ hasText: /^Signed in at \d\d:\d\d as Operator in the account 111122223333\.$/ });
if ((await signedIn.count()) !== 1) problems.push("the sign-in does not say when and as whom it signed in");
// Sign in again shows its result (#218).
await press("Sign in again");
await page.getByRole("alert").filter({ hasText: /^Signed in again at \d\d:\d\d as Operator/ }).waitFor({ timeout: 30000 });
await shoot("signed-in");
await press("Continue");

await heading("Choose the network of the control plane.", 120000);
const networks = await page.getByRole("radio").count();
const proposed = await page.locator(".choice", { has: page.locator(".tag", { hasText: "proposed" }) }).count();
if (networks !== 2) problems.push(`the page lists ${networks} choices, want the network of the fixture and a new network`);
if (proposed !== 1) problems.push(`${proposed} choices are marked as proposed, want 1`);
const regionField = page.getByLabel("Region");
if ((await regionField.locator("option").count()) !== 2) problems.push("the page does not list the 2 regions of the fixture");
if (await regionField.inputValue() !== "us-west-2" || surveyed[0] !== "us-west-2") {
  problems.push(`the survey does not preselect the region of the sign-in: it asked for ${JSON.stringify(surveyed)}`);
}
// The network of another account, with no router that this account sees, can be chosen.
const shared = page.getByRole("radio", { name: /^apps/ });
if (await shared.isDisabled() || !(await shared.isChecked())) problems.push("the shared network is not proposed and enabled");
// The test from this machine finds nothing at 192.0.2.10: a warning that the person can accept.
await page.getByText("Path from this machine: not reachable from this machine").waitFor({ timeout: 30000 });
const where = await page.locator("main").textContent();
for (const want of ["shared from another account", "Shared from another account.", "found no router in it",
  "cannot see its route tables", "192.0.2.10:443 (an interface endpoint): no answer", "You can use the network anyway"]) {
  if (!where.includes(want)) problems.push(`the step Network lacks "${want}"`);
}
await page.getByLabel("Another address range").fill("192.168.40.0/24");
await press("Add the range");
const added = await page.locator("main").textContent();
if (!added.includes("admits the address ranges of the network and 192.168.40.0/24") || added.includes("[object")) {
  problems.push("the step Network does not list the added access range");
}
await shoot("network");
await press("Use this network anyway");

await heading("Choose the language model of S.R.C.");
if (!(await page.getByRole("radio", { name: /^A model on this machine/ }).isDisabled())) {
  problems.push("the model on this machine is offered for AWS");
}
if (!(await page.getByRole("radio", { name: /^Amazon Bedrock in this account/ }).isChecked())) {
  problems.push("Amazon Bedrock is not the default on AWS");
}
const heavy = page.getByLabel("Model of the Author, the Investigator and the Reviewer");
await heavy.waitFor({ timeout: 30000 });
const offered = await heavy.locator("option").allTextContents();
if (offered.length !== 4 || !offered[0].includes("anthropic") || !offered[3].includes("kimi")) {
  problems.push(`the profiles are ${offered.join(", ")}, want the 4 of the fixture, Anthropic first`);
}
if (await heavy.inputValue() !== "us.anthropic.claude-sonnet-5-5" ||
  await page.getByLabel("Model of Triage and the Explainer").inputValue() !== "us.anthropic.claude-haiku-5-5") {
  problems.push("the defaults are not Sonnet 5.5 and Haiku 5.5");
}
await heavy.selectOption("us.moonshotai.kimi-k3.1");
if (!(await page.locator("main").textContent()).includes("no price for us.moonshotai.kimi-k3.1")) {
  problems.push("the step does not say that a model with no price stops at the token limit");
}
await heavy.selectOption("global.anthropic.claude-sonnet-5-5");
await shoot("model");
await press("Check the models and continue");

await heading("Choose the names and the tags.", 60000);
const chosen = (await api("/api/state")).state;
if (chosen.key_choice !== "bedrock" || chosen.bedrock_models.reviewer !== "global.anthropic.claude-sonnet-5-5" ||
  chosen.bedrock_models.explainer !== "us.anthropic.claude-haiku-5-5") {
  problems.push(`the choice of the model is ${JSON.stringify([chosen.key_choice, chosen.bedrock_models])}`);
}
await shoot("names-and-tags");
const zones = page.getByRole("radiogroup", { name: "Zone" }).getByRole("radio");
if ((await zones.count()) !== 2) problems.push(`the page lists ${await zones.count()} zones, want the 2 of the fixture`);
if (!(await page.getByRole("radio", { name: /not delegated/ }).isDisabled())) {
  problems.push("the zone that the parent does not delegate can be chosen");
}
if ((await page.getByRole("radio", { checked: true }).count()) !== 1) problems.push("no zone is chosen");
const details = await page.locator("main").textContent();
if (!details.includes("The rule names the tags example:owner")) problems.push("the page does not name the required tag");
await page.getByLabel("example:owner").fill(tagValue);
await press("Continue");

await heading("This is what S.R.C. creates in your AWS account.");
// The first count of the stand-in gives subnet-0b 10 free addresses: the review blocks Create.
const create = page.getByRole("button", { name: "Create", exact: true });
await page.getByRole("heading", { level: 2, name: "Free addresses" }).waitFor({ timeout: 30000 });
const blocked = await page.locator("main").textContent();
for (const want of ["The account has no room for the run. Create cannot start.",
  "the subnet subnet-0b has 10 free addresses, and each chosen subnet needs 16"]) {
  if (!blocked.includes(want)) problems.push(`the blocked review lacks "${want}": start the wizard with SRC_FIXTURE_SMALL_SUBNET=subnet-0b`);
}
if (!(await create.isDisabled())) problems.push("Create is possible while a subnet is too small");
await shoot("review-blocked");
await press("Check again");
await page.getByText("The account has no room for the run.").waitFor({ state: "detached", timeout: 30000 });
if (await create.isDisabled()) problems.push("Create stays disabled after the subnet has room");
const state = await api("/api/state");
const preflight = state.preflight;
if (preflight?.need_each !== 16 || preflight.need_total !== 76 || preflight.free_total !== 380 ||
  preflight.quotas.length !== 5 || preflight.blocked.length !== 0) {
  problems.push(`the preflight is ${JSON.stringify(preflight)}`);
}
const weekly = state.aws_plan.weekly_usd.toFixed(2);
const review = await page.locator("main").textContent();
for (const want of ["t4g.small", "auto scaling group of one", "db.t4g.micro", "machine image and its snapshot",
  "Two names in example.com", "src-clanker.example.com", "Layer 00-bootstrap", "Images", "Log groups",
  "example:owner (values not shown)", "admits only the address ranges of the network and the access ranges " +
  "192.168.40.0/24", "The test from this machine: not reachable from this machine", "clanker_env=clanker",
  weekly, "US West (Oregon)", "What Create does", "Build and push the images of the application", "111122223333",
  "Amazon Bedrock in this account, us-west-2: global.anthropic.claude-sonnet-5-5 for the Author",
  "us.anthropic.claude-haiku-5-5 for Triage and the Explainer", "Bedrock bills each token to this account",
  "Access to Amazon Bedrock", "Amazon Bedrock bills to this account for each token",
  "S.R.C. stops the model calls of a day at 5 USD at list price.",
  "People who must approve a high-risk (T3) change2 people", "Free addresses", "subnet-0b", "Together",
  "76 in all", "Quotas of the region", "Application Load Balancers per Region", "Fargate On-Demand vCPUs",
  "VPC security groups per Region", "src-clanker.example.com", "clanker-clanker-state-111122223333",
  "15 names that start with clanker-clanker-", "The run uses no Elastic IP address",
  "Create shows each plan of the home stack before it applies it"]) {
  if (!review.includes(want)) problems.push(`the review lacks "${want}"`);
}
checkPrivate("the review", review);
await shoot("review");

// Until Create, every call reads, or makes a dry run.
const beforeCreate = (await readFile(fixtureLog, "utf8")).trim().split("\n");
// The one small call of each Bedrock model changes nothing either.
const reads = /^(configure list-profiles|sts (get-caller-identity|decode-authorization-message)|(ec2|ecs) (describe|list)-[a-z-]+|iam (get-role|simulate-principal-policy|list-roles|list-role-tags)|route53 (list-hosted-zones|get-hosted-zone|list-resource-record-sets)|ssm get-parameter|ec2 run-instances .*--dry-run|bedrock (list|get)-inference-profiles?|bedrock-runtime converse|service-quotas get-service-quota|elbv2 describe-load-balancers|eks list-clusters|cloudwatch get-metric-statistics|s3api (head-bucket|get-bucket-tagging)) /;
const converse = beforeCreate.filter((call) => call.startsWith("bedrock-runtime converse")).length;
if (converse !== 2) problems.push(`the wizard called Converse ${converse} times, want once for each of the 2 models`);
for (const call of beforeCreate) {
  if (!reads.test(`${call} `)) problems.push(`the wizard made a call that is not a read before Create: aws ${call}`);
}

// The stand-in of ops fails once, so the first Create stops at the image of the core.
await press("Create");
const stopped = page.getByRole("heading", { level: 1, name: "The installation stopped." });
const finished = page.getByRole("heading", { level: 1, name: "S.R.C. runs in your AWS account." });
await stopped.or(finished).waitFor({ timeout: 300000 });
if (await finished.isVisible()) {
  problems.push('the first Create did not stop: start the wizard with SRC_FIXTURE_FAIL="ops image create"');
} else {
  await shoot("create-stopped");
  const failedStep = await page.locator(".job-steps li.is-failed").textContent();
  if (failedStep !== "Build the machine image of the core") problems.push(`the failed step is "${failedStep}"`);
  if (!(await page.getByRole("button", { name: "Remove clanker" }).isDisabled())) {
    problems.push("Remove after a failed Create is possible without the name of the environment");
  }
  await press("Create again");
}
await heading("S.R.C. runs in your AWS account.", 300000);
await shoot("done");
await page.reload();
await heading("S.R.C. runs in your AWS account.");
const done = await page.locator("main").textContent();
for (const want of ["http://127.0.0.1:7182", "admin@src-clanker-idp.example.com", "tofu output -raw admin_password",
  `${weekly} USD`]) {
  if (!done.includes(want)) problems.push(`the page after Create lacks "${want}"`);
}
checkPrivate("the page after Create", done);
const installed = await api("/api/state");
if (installed.state.t3_approvers !== 2) problems.push(`the state has ${installed.state.t3_approvers} approvers, want 2`);
// The stand-in of tofu prints home.tfvars as a plan prints it.
if (!installed.job.lines.some((line) => line.trim() === "~ t3_approvers = 2")) {
  problems.push("Create did not give the home stack t3_approvers = 2");
}
if (!installed.job.lines.some((line) => line.startsWith("Amazon Bedrock in us-west-2 answered with"))) {
  problems.push("Create did not check the Bedrock models");
}
if (!installed.job.lines.includes("The image of the core is ami-0f1c7e00000001, with the snapshot snap-0f1c7e00000001.") ||
  installed.job.lines.some((line) => line.startsWith("$ make bundle"))) {
  problems.push("Create again did not go on from the image of the core");
}
// The second Create plans phase 1 again, which changes nothing, and then phase 2.
const planned = installed.job.plans.map((plan) => `${plan.title}: ${plan.add}/${plan.change}/${plan.destroy}`);
if (planned.join(", ") !== "phase 1: 0/0/0, phase 2: 1/0/0") problems.push(`the plans of Create again are ${planned.join(", ")}`);
if (!installed.job.lines.some((line) => line.startsWith("This machine reached Keycloak through the load balancer"))) {
  problems.push("Create did not check Keycloak through the load balancer from this machine");
}
if (!installed.job.lines.some((line) => line.trim() === '~ access_cidrs = ["192.168.40.0/24"]') ||
  installed.job.lines.some((line) => line.includes("router_security_group_id"))) {
  problems.push("Create did not give the home stack the access range without a router");
}
if (installed.job.steps.length !== 10 || installed.job.status !== "done") {
  problems.push(`the installation ended ${installed.job.status} with ${installed.job.steps.length} steps`);
}
checkPrivate("the log of Create", installed.job.lines.join("\n"));
checkPrivate("the state of the wizard", JSON.stringify(installed));
if (!installed.job.lines.some((line) => line.includes('"example:owner" = "(hidden)"'))) {
  problems.push("the log of Create does not show the tag hidden");
}

const remove = page.getByRole("button", { name: "Remove clanker" });
if (!(await remove.isDisabled())) problems.push("Remove is possible without the name of the environment");
// Typing keeps the focus in the field, and the button follows the text.
const confirm = page.getByLabel("Name of the environment");
await confirm.pressSequentially("clanker");
if (!(await confirm.evaluate((input) => input === document.activeElement))) problems.push("the field lost the focus while typing");
if (await remove.isDisabled()) problems.push("Remove stays disabled with the name of the environment");
await remove.click();
await heading("S.R.C. is removed from your AWS account.", 300000);
await shoot("removed");
const removed = await api("/api/state");
if (removed.job.steps.length !== 7 || removed.state.installed) {
  problems.push(`the removal ended with ${removed.job.steps.length} steps and installed=${removed.state.installed}`);
}
if (!removed.job.lines.some((line) => line.startsWith("Nothing is left"))) problems.push("the removal did not check what is left");
const removal = removed.job.plans.map((plan) => `${plan.title}: ${plan.add}/${plan.change}/${plan.destroy}`);
if (removal.join(", ") !== "removal: 0/0/1") problems.push(`the plans of Remove are ${removal.join(", ")}`);
if (!(await page.locator("main").textContent()).includes("Plans of the home stack")) {
  problems.push("the page of the removal does not show the plan of the home stack");
}
checkPrivate("the log of Remove", removed.job.lines.join("\n"));

await browser.close();
health.close();

// No launch: every call of ec2 run-instances is a dry run.
const calls = (await readFile(fixtureLog, "utf8")).trim().split("\n");
for (const call of calls) {
  if (call.startsWith("ec2 run-instances") && !call.includes("--dry-run")) problems.push(`a launch: aws ${call}`);
  // A participant of a shared network cannot use the default group of its owner.
  if (call.startsWith("ec2 run-instances") && call.includes("--subnet-id") && !call.includes("--security-group-ids")) {
    problems.push(`a dry run in a subnet of the shared network without a group of this account: aws ${call}`);
  }
  checkPrivate("a call of the aws program", call.startsWith("ec2 run-instances") ? "" : call);
}

if (problems.length > 0) {
  console.error(`FAILED:\n${problems.join("\n")}`);
  process.exit(1);
}
console.log("RESULT: the wizard signed in with the region of --region and showed the result of Sign in again, " +
  `surveyed the fixture account with ${beforeCreate.length} calls that read, offered the network that another account ` +
  "shares with no router of this account, warned that this machine does not reach it and let the person go on with " +
  "an access range, checked the required tags without the default group of the owner, chose " +
  "Amazon Bedrock after one call of each model, blocked Create while a subnet had too few free addresses and " +
  "allowed it after Check again, stopped " +
  "Create at the image of the core, went on from there, reached Keycloak through the stand-in of the load balancer, " +
  "created the control plane with the stand-ins in 10 steps, " +
  "kept Done after a reload, removed it in 7 steps, and showed no private value");
