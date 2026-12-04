// Walk through the setup wizard for Google Cloud in a real browser: the choice of Google Cloud, the check of the OAuth
// client of S.R.C. (missing, then there after Check again), Sign in with Google on the page of the stand-in, which
// comes back to the loopback address of the wizard, the email of the person and the projects that the person can see,
// the choice of a project, and the read-only survey of the project with the call of the model. The wizard then starts again, as after a restart of the machine or of the app: the
// sign-in and the project stay. The walk runs against the stand-in for Google of scripts/verify/fakegoogle, never
// against Google, and checks that no page, log, output or file of the setup shows a token of the stand-in.
// Usage: node scripts/setup-gcp-signin-check.mjs <clanker binary> <fakegoogle binary> <empty work directory>
//   [screenshot directory]
// Build the binaries first, for example with go build -o <directory>/clanker ./cmd/clanker and
// go build -o <directory>/fakegoogle ./scripts/verify/fakegoogle. The walk starts the stand-in on 127.0.0.1:7185 and
// `clanker setup` on 127.0.0.1:7177 from the root of the repository. Both get a home in the work directory and no
// other variable than PATH; the wizard also gets CLANKER_TEST_GOOGLE_ENDPOINT, which keeps its tokens in a file of
// that home, never in the keychain. The log of each start of the wizard goes to wizard-N.log in the work directory.
import { spawn } from "node:child_process";
import { createWriteStream } from "node:fs";
import { mkdir, readFile, readdir, rename } from "node:fs/promises";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { chromium } from "playwright";

const [binary, fakegoogle, work, shots] = process.argv.slice(2);
if (binary === undefined || fakegoogle === undefined || work === undefined) {
  console.error("usage: node scripts/setup-gcp-signin-check.mjs <clanker binary> <fakegoogle binary> " +
    "<empty work directory> [screenshot directory]");
  process.exit(2);
}
if ((await readdir(work).catch(() => [])).length > 0) {
  console.error(`FAILED: ${work} is not empty. The walk needs a new or empty work directory.`);
  process.exit(2);
}
await mkdir(work, { recursive: true });
if (shots !== undefined) await mkdir(shots, { recursive: true });

// Every token, code and the client secret of the stand-in start with this text.
const secretPrefix = "gcpauthtest-";
const email = "person@example.com";
const googleURL = "http://127.0.0.1:7185";
const repo = fileURLToPath(new URL("../..", import.meta.url)).replace(/\/$/, "");
const home = join(work, "home");
const gcpDir = join(home, ".clanker", "gcp");
const client = join(gcpDir, "oauth-client.json");
const env = { HOME: home, PATH: "/usr/bin:/bin" };
const wizardEnv = { ...env, CLANKER_TEST_GOOGLE_ENDPOINT: googleURL };
const wizardArgs = ["setup", "--no-browser", "--data", join(work, "data"), "--source", repo,
  "--setup-addr", "127.0.0.1:7177"];
let wizard = null;
let google = null;
let starts = 0;
const outputs = [];
process.on("exit", () => {
  wizard?.kill("SIGKILL");
  google?.kill("SIGKILL");
});

// startProgram starts a program of the walk, writes its errors to log in the work directory, and returns its
// process and the first line of its output that matches ready.
function startProgram(file, args, programEnv, log, ready) {
  const child = spawn(file, args, { cwd: repo, env: programEnv, stdio: ["ignore", "pipe", "pipe"] });
  child.stderr.pipe(createWriteStream(join(work, log)));
  let printed = "";
  const line = new Promise((resolve, reject) => {
    child.stdout.on("data", (chunk) => {
      printed += chunk;
      outputs[outputs.length - 1] = printed;
      const found = ready.exec(printed);
      if (found) resolve(found[0]);
    });
    child.once("exit", (status) => reject(new Error(`${file} stopped with status ${status}: ${printed}. ` +
      `Its log is ${log} in ${work}.`)));
  });
  outputs.push("");
  return { child, line };
}

const started = startProgram(fakegoogle, ["--addr", "127.0.0.1:7185", "--client-dir", gcpDir], env,
  "fakegoogle.log", /the stand-in for Google answers at/);
google = started.child;
await started.line;
// The check of the OAuth client finds no client first.
await rename(client, `${client}.away`);

function startWizard() {
  starts += 1;
  const { child, line } = startProgram(binary, wizardArgs, wizardEnv, `wizard-${starts}.log`,
    /http:\/\/127\.0\.0\.1:7177\/\?token=[0-9a-f]+/);
  wizard = child;
  return line;
}

async function stopWizard() {
  if (wizard.exitCode !== null) return;
  const stopped = new Promise((resolve) => wizard.once("exit", resolve));
  wizard.kill("SIGINT");
  await stopped;
}

const browser = await chromium.launch();
const context = await browser.newContext({ viewport: { width: 1280, height: 860 } });
const page = await context.newPage();
const problems = [];
// refusals is the number of failed answers that the walk expects next: the browser logs each one as an error.
let refusals = 0;
page.on("console", (message) => {
  if (message.type() !== "error") return;
  if (refusals > 0 && /status of 4\d\d/.test(message.text())) {
    refusals -= 1;
    return;
  }
  problems.push(`console error: ${message.text()}`);
});
page.on("pageerror", (error) => problems.push(`page error: ${error.message}`));
context.on("request", (request) => {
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
  if (text.includes(secretPrefix)) problems.push(`${where} shows a token of the stand-in`);
};
const checkPage = async (where) => checkPrivate(where, await page.locator("body").innerHTML());

let address = await startWizard();
await page.goto(address);
await heading("Where do you want S.R.C. to run?");
await page.getByRole("radio", { name: /Your Google Cloud project/ }).check({ force: true });
if (await page.getByRole("radiogroup", { name: "People who must approve a high-risk (T3) change" }).count() > 0) {
  problems.push("the target step asks for the approvers of Google Cloud, which phase 1 does not need");
}
await shoot("target");
await press("Continue");

await heading("This machine needs a few things first.");
const steps = await page.locator("#steps li").allTextContents();
for (const absent of ["Language model"]) {
  if (steps.includes(absent)) problems.push(`the steps for Google Cloud include "${absent}"`);
}
for (const want of ["Sign in", "Project", "Survey", "Network", "Review", "Create", "Done"]) {
  if (!steps.includes(want)) problems.push(`the steps for Google Cloud lack "${want}"`);
}
const mainText = async () => page.locator("main").textContent();
if (!(await mainText()).includes(client)) problems.push("the check does not name the client file");
await shoot("checks-missing");
await rename(`${client}.away`, client);
await press("Check again");
await heading("This machine is ready.");
await press("Continue");

await heading("Sign in to Google Cloud");
await press("Sign in with Google");
const link = page.getByRole("link", { name: "Open the sign-in page of Google" });
await link.waitFor({ timeout: 15000 });
await shoot("waiting");
// The person opens the page of Google, which approves at once and comes back to the loopback address of the wizard.
const [popup] = await Promise.all([context.waitForEvent("page"), link.click()]);
await popup.getByText("You are signed in to Google Cloud").waitFor({ timeout: 15000 });
checkPrivate("the page of the loopback address", await popup.content());
await popup.close();

await heading("Choose the project", 15000);
const project = page.getByLabel(/^Project/);
await project.waitFor({ timeout: 15000 });
if (!(await mainText()).includes(email)) problems.push("the project step does not show the email");
const projects = await project.locator("option:not([value=''])").allTextContents();
if (projects.join(", ") !== "Alpha (alpha-project), Beta (beta-project), Gamma (gamma-project)") {
  problems.push(`the project step shows ${projects.join(", ")}`);
}
await checkPage("the project step");
await project.selectOption("beta-project");
await press("Choose this project");
await page.getByText("The project beta-project is chosen.").waitFor({ timeout: 15000 });
await shoot("project");

// The survey of the project in the default region, with the call of the model. The stand-in answers with the fixture
// of scripts/verify/fakegoogle: one API not enabled, one permission missing, an organization that does not allow the
// deny policy, policies that block, check and pass, and C4A machines in two zones.
await press("Continue");
await heading("Survey the project");
if (await page.getByLabel(/^Region/).inputValue() !== "us-central1") problems.push("the survey does not offer us-central1");
await page.getByRole("checkbox", { name: /Also call Claude on Vertex AI once/ }).check();
await press("Survey the project");
await page.getByRole("heading", { level: 2, name: "Organization policies" }).waitFor({ timeout: 30000 });
const report = await mainText();
for (const want of ["only read the project. It changed nothing and enabled nothing", "run.googleapis.com",
  "run.jobs.create", "On the project: yes", "On the organization organizations/1234: no",
  "compute.trustedImageProjects", "yes: the list does not trust projects/beta-project",
  "check: every VM must be a Shielded VM", "us-central1-a", "CPUS 2 used of 24", "claude-opus-5-5 answers: yes"]) {
  if (!report.includes(want)) problems.push(`the survey does not show "${want}"`);
}
if (report.includes("gcptest does not answer")) problems.push("the survey called a method that the stand-in lacks");
await checkPage("the survey step");
await shoot("survey");

// A new start of the wizard keeps the sign-in and the project.
await stopWizard();
address = await startWizard();
await page.goto(address);
await heading("Where do you want S.R.C. to run?");
if (!(await page.getByRole("radio", { name: /Your Google Cloud project/ }).isChecked())) {
  problems.push("a new start does not keep Google Cloud");
}
await press("Continue");
await heading("This machine is ready.");
await press("Continue");
await heading("Sign in to Google Cloud");
await page.getByText(`Signed in to Google Cloud as ${email}.`).waitFor({ timeout: 15000 });
await checkPage("the sign-in step after a new start");
await shoot("signed-in-again");
await press("Continue");
await heading("Choose the project");
await project.waitFor({ timeout: 15000 });
if (await project.inputValue() !== "beta-project") problems.push("a new start does not keep the project");
await shoot("project-again");
await stopWizard();
await browser.close();

for (let start = 1; start <= starts; start += 1) {
  checkPrivate(`wizard-${start}.log`, await readFile(join(work, `wizard-${start}.log`), "utf8"));
}
outputs.forEach((output, index) => checkPrivate(`the output of program ${index + 1}`, output));
const saved = await readFile(join(work, "data", "setup.json"), "utf8");
checkPrivate("setup.json", saved);
if (saved.includes(email)) problems.push("setup.json holds the email of the person");
if (!saved.includes('"gcp_project": "beta-project"')) problems.push("setup.json does not hold the project");
const account = await readFile(join(gcpDir, "account.json"), "utf8");
checkPrivate("account.json", account);
const tokens = await readFile(join(gcpDir, "token.json"), "utf8");
if (!tokens.includes(secretPrefix)) problems.push("the tokens are not in token.json of the home of the walk");

if (problems.length > 0) {
  console.error(`FAILED:\n${problems.join("\n")}`);
  process.exit(1);
}
console.log("RESULT: the wizard offered Google Cloud with the steps Sign in, Project, Survey, Network, Review, " +
  "Create and Done, found the " +
  "missing OAuth client and found it after Check again, signed in with Google through the page of the stand-in and " +
  "the loopback address, showed the email and the 3 projects, kept the chosen project, surveyed it with the call " +
  "of the model and showed the APIs, permissions, deny guard, policies, Arm zones and quota, kept the sign-in and the " +
  "project after a new start, and showed no token");
process.exit(0);
