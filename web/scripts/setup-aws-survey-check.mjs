// Walk through the setup wizard for AWS in a real browser: the sign-in with a profile and the region of the command,
// the sign-in with IAM Identity Center on the access portal with the code of the page, the survey of a
// network that another account shares and that no router of this account serves, the test of the path from this
// machine, an access range, Amazon Bedrock as the language model, the names and tags with the tag policy of the
// organization, which refuses a value, and a database for production in two zones, the review with the preflight of
// the account (Create blocked by a small subnet, then Check again), a Create that fails at the image of the core,
// Create again, a reload, the review of a second run of the same checkout, the network of the installation, which the
// step Network keeps, a review whose check of the account arrives late,
// and Remove with the summaries of the plans of the home stack. During Create again the sign-in ends: the step waits,
// the person signs in again on the portal, and the step goes on. The walk runs against the
// stand-ins of scripts/fixtures/aws-account for tofu, docker, ops, make and pnpm, and against the fixture account of
// scripts/verify/fakeaccount for the calls of the AWS SDK, never against an account. The
// failed Create ends with the reason of an access denial, which the wizard reads with the IAM toolbox. It serves
// /healthz for the stand-in of the load balancer, and a stand-in of IAM Identity Center, of STS and of the IAM toolbox
// at 127.0.0.1:7183. After Create, the wizard starts again twice, as after a restart of the machine or of the app:
// the page of the control plane checks the dashboard with no AWS sign-in, says when it does not answer, opens it, and
// asks for the sign-in only for Change or upgrade… and Remove…, which then go on to the review and to the removal.
// Usage: node scripts/setup-aws-survey-check.mjs <clanker binary> <fakeaccount binary> <empty work directory>
//   [screenshot directory]
// Build the binaries first, for example with go build -o <directory>/clanker ./cmd/clanker and
// go build -o <directory>/fakeaccount ./scripts/verify/fakeaccount. The walk starts the fixture account on
// 127.0.0.1:7184, and `clanker setup` on 127.0.0.1:7179 from the root of the repository. Both get the stand-ins first
// in PATH, a home in the work directory whose AWS credentials file has the profile fixture-operator, the variables of
// the stand-ins and no other variable; the wizard also gets the endpoints of the stand-ins. The log of each start of
// the wizard goes to wizard-N.log in the work directory, and that of the fixture account to fakeaccount.log.
import { spawn } from "node:child_process";
import { createWriteStream } from "node:fs";
import { mkdir, readFile, readdir, writeFile } from "node:fs/promises";
import { createServer } from "node:http";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { chromium } from "playwright";

const [binary, fakeaccount, work, shots] = process.argv.slice(2);
if (binary === undefined || fakeaccount === undefined || work === undefined) {
  console.error("usage: node scripts/setup-aws-survey-check.mjs <clanker binary> <fakeaccount binary> " +
    "<empty work directory> [screenshot directory]");
  process.exit(2);
}
if ((await readdir(work).catch(() => [])).length > 0) {
  console.error(`FAILED: ${work} is not empty. The walk needs a new or empty work directory.`);
  process.exit(2);
}
if (shots !== undefined) await mkdir(shots, { recursive: true });

// The private values of the walk. No page, log line or state may show them.
const tagValue = "owner@example.com";
const modelKey = "sk-or-v1-0000000000000000000000-walk";
const portalSecrets = ["walk-portal-access-token", "walk-portal-refresh-token", "walk-client-secret",
  "walk-device-code", "walk-role-secret-key", "walk-role-session-token", "ASIAWALKROLE00000001",
  "aws-walk@example.com"];

// The stand-in of the load balancer: the dashboard of the stand-in core answers /healthz, and Keycloak its
// discovery document. The walk makes the dashboard fail, and makes it name a release, after Create: the installer
// compares the release that it names with the release of the run.
const discovery = "/realms/clanker/.well-known/openid-configuration";
const dashboard = { url: "http://127.0.0.1:7182", up: true, release: "" };
const health = createServer((request, response) => {
  if (request.url === discovery) {
    response.writeHead(200, { "Content-Type": "application/json" })
      .end(JSON.stringify({ issuer: "http://127.0.0.1:7182/realms/clanker" }));
    return;
  }
  if (request.url !== "/healthz") {
    response.writeHead(404).end();
    return;
  }
  response.writeHead(dashboard.up ? 200 : 503, dashboard.release ? { "X-Clanker-Version": dashboard.release } : {})
    .end();
});
await new Promise((resolve) => health.listen(7182, "127.0.0.1", resolve));

// The stand-in of IAM Identity Center: the OIDC API and the access portal, in the wire format of the AWS SDK. The
// person approves the code when the page /device is requested. The role credentials last 40 minutes, so the wizard
// gets new ones for each program. After the call of the credentials number revokeAt, the portal refuses the token and
// its refresh, as when the session of the person ends, until a new sign-in.
const portalURL = "http://127.0.0.1:7183";
const sso = { approved: false, revoked: false, credentials: 0, revokeAt: Infinity, signIns: 0, stsKeys: [],
  decoded: 0, details: [] };
// stsIdentity answers GetCallerIdentity of STS, in its XML, and records the access key ID that signed the request.
const stsIdentity = (request, response) => {
  sso.stsKeys.push(/Credential=([A-Z0-9]+)\//.exec(request.headers.authorization ?? "")?.[1] ?? "unsigned");
  response.writeHead(200, { "Content-Type": "text/xml" }).end("<GetCallerIdentityResponse><GetCallerIdentityResult>" +
    "<Account>111122223333</Account><Arn>arn:aws:sts::111122223333:assumed-role/Operator/fixture</Arn>" +
    "<UserId>AROAWALK:fixture</UserId></GetCallerIdentityResult></GetCallerIdentityResponse>");
};
// The refusal of a dry run of a launch without the required tag, decoded: a statement whose condition names the tag.
const decodedRefusal = JSON.stringify({ allowed: false, explicitDeny: true, matchedStatements: { items: [{
  statementId: "DenyLaunchWithoutOwner", effect: "DENY", conditions: { items: [{ key: "aws:RequestTag/example:owner",
    values: { items: [{ value: "true" }] } }] } }] }, context: { action: "ec2:RunInstances",
  resource: "arn:aws:ec2:us-west-2:111122223333:instance/*", conditions: { items: [] } } });
// stsDecode answers DecodeAuthorizationMessage of STS, in its XML.
const stsDecode = (response) => {
  sso.decoded += 1;
  const escaped = decodedRefusal.replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;");
  response.writeHead(200, { "Content-Type": "text/xml" }).end("<DecodeAuthorizationMessageResponse>" +
    `<DecodeAuthorizationMessageResult><DecodedMessage>${escaped}</DecodedMessage>` +
    "</DecodeAuthorizationMessageResult></DecodeAuthorizationMessageResponse>");
};
// The authorization ID of the denial of the stand-in of ops (SRC_FIXTURE_DENIED), and its details as the IAM toolbox
// gives them in us-east-1, where IAM records its denials: a service control policy denies to pass the role of the
// import of a snapshot, for a request with the tag of the person.
const deniedID = "d0e1f2g3h4i5j6k7l8m9n0o1p";
const deniedDetails = {
  evaluations: [{ action: "iam:PassRole", resource: "arn:aws:iam::111122223333:role/vmimport",
    evaluatedEffect: "EXPLICIT_DENY", context: {}, checks: [{ checkType: "SERVICE_CONTROL_POLICY",
      evaluatedEffect: "EXPLICIT_DENY", targetArn: "arn:aws:organizations::999999999999:ou/o-walk/ou-walk-1",
      relevantPolicyTypes: ["SERVICE_CONTROL_POLICY"], matchedPolicies: [{
        uri: "arn:aws:organizations::999999999999:policy/o-walk/service_control_policy/p-walk1",
        matchedStatements: [{ sid: "DenyPassingTheImportRole", evaluatedEffect: "DENY" }] }] }] }],
  requestContext: { "aws:RequestTag/example:owner": tagValue, "aws:RequestedRegion": "us-west-2",
    "aws:SourceIp": "198.51.100.77" },
  policies: [{ type: "SERVICE_CONTROL_POLICY", inline: false,
    uri: "arn:aws:organizations::999999999999:policy/o-walk/service_control_policy/p-walk1",
    attachedTo: [{ arn: "arn:aws:organizations::999999999999:ou/o-walk/ou-walk-1" }] }],
};
const ssoAnswer = (response, status, value, kind) => {
  const headers = { "Content-Type": "application/json" };
  if (kind) headers["X-Amzn-ErrorType"] = kind;
  response.writeHead(status, headers).end(JSON.stringify(kind ? { __type: kind, message: kind } : value));
};
const ssoToken = (response, body) => {
  if (body.grantType === "refresh_token") {
    if (sso.revoked) return ssoAnswer(response, 400, null, "InvalidGrantException");
  } else if (!sso.approved) {
    return ssoAnswer(response, 400, null, "AuthorizationPendingException");
  } else {
    sso.signIns += 1;
    sso.revoked = false;
  }
  return ssoAnswer(response, 200, { accessToken: portalSecrets[0], expiresIn: 28800, refreshToken: portalSecrets[1],
    tokenType: "Bearer" });
};
const ssoPortal = (response, url, bearer) => {
  if (url.pathname === "/federation/credentials" && !sso.revoked) {
    sso.credentials += 1;
    if (sso.credentials >= sso.revokeAt) {
      sso.revoked = true;
      sso.revokeAt = Infinity;
    }
  }
  if (sso.revoked || bearer !== portalSecrets[0]) return ssoAnswer(response, 401, null, "UnauthorizedException");
  const account = url.searchParams.get("account_id");
  const answers = {
    "/assignment/accounts": { accountList: [{ accountId: "111122223333", accountName: "Walk",
      emailAddress: portalSecrets[7] }] },
    "/assignment/roles": { roleList: [{ roleName: "Operator", accountId: account },
      { roleName: "ReadOnly", accountId: account }] },
    "/federation/credentials": { roleCredentials: { accessKeyId: portalSecrets[6], secretAccessKey: portalSecrets[4],
      sessionToken: portalSecrets[5], expiration: Date.now() + 40 * 60 * 1000 } },
  };
  return answers[url.pathname] ? ssoAnswer(response, 200, answers[url.pathname])
    : response.writeHead(404).end();
};
const identityCenter = createServer((request, response) => {
  let data = "";
  request.on("data", (chunk) => { data += chunk; });
  request.on("end", () => {
    const url = new URL(request.url, portalURL);
    if (url.pathname === "/" && new URLSearchParams(data).get("Action") === "GetCallerIdentity") {
      return stsIdentity(request, response);
    }
    if (url.pathname === "/" && new URLSearchParams(data).get("Action") === "DecodeAuthorizationMessage") {
      return stsDecode(response);
    }
    if (url.pathname.startsWith("/authorization-details/")) {
      const id = url.pathname.slice("/authorization-details/".length);
      sso.details.push(`${id} ${/Credential=[^/]+\/[0-9]+\/([a-z0-9-]+)\//.exec(request.headers.authorization ?? "")?.[1]}`);
      return id === deniedID ? ssoAnswer(response, 200, deniedDetails)
        : ssoAnswer(response, 404, null, "ResourceNotFoundException");
    }
    const body = data ? JSON.parse(data) : {};
    if (url.pathname === "/client/register") {
      return ssoAnswer(response, 200, { clientId: "walk-client", clientSecret: portalSecrets[2],
        clientIdIssuedAt: Math.floor(Date.now() / 1000), clientSecretExpiresAt: Math.floor(Date.now() / 1000) + 86400 });
    }
    if (url.pathname === "/device_authorization") {
      if (body.startUrl !== "https://example.awsapps.com/start") problems.push(`a sign-in at ${body.startUrl}`);
      sso.approved = false;
      return ssoAnswer(response, 200, { deviceCode: portalSecrets[3], userCode: "WALK-CODE", expiresIn: 600,
        interval: 1, verificationUri: `${portalURL}/device`,
        verificationUriComplete: `${portalURL}/device?user_code=WALK-CODE` });
    }
    if (url.pathname === "/device") {
      sso.approved = true;
      return response.writeHead(200).end("approved");
    }
    if (url.pathname === "/token") return ssoToken(response, body);
    return ssoPortal(response, url, request.headers["x-amz-sso_bearer_token"]);
  });
});
await new Promise((resolve) => identityCenter.listen(7183, "127.0.0.1", resolve));

// The wizard, with the stand-ins and an empty home and data directory, so that no call reaches an account. Each start
// uses the same directories, as a new start of the wizard on the same machine does.
const repo = fileURLToPath(new URL("../..", import.meta.url)).replace(/\/$/, "");
const home = join(work, "home");
const fixtureLog = join(work, "fixture.log");
await mkdir(join(home, ".aws"), { recursive: true });
await mkdir(join(work, "fixture-state"));
await writeFile(join(home, ".aws", "credentials"),
  "[fixture-operator]\naws_access_key_id = AKIAWALKPROFILE00001\naws_secret_access_key = walk-profile-secret\n");
const fixtureEnv = { HOME: home, PATH: `${repo}/web/scripts/fixtures/aws-account:/usr/bin:/bin`,
  SRC_FIXTURE_LOG: fixtureLog, SRC_FIXTURE_STATE: join(work, "fixture-state"), SRC_FIXTURE_CORE_URL: dashboard.url,
  SRC_FIXTURE_FAIL: "ops image create", SRC_FIXTURE_DENIED: deniedID, SRC_FIXTURE_SMALL_SUBNET: "subnet-0b",
  SRC_FIXTURE_SHARED: "1", SRC_FIXTURE_IDP_URL: dashboard.url };
const accountURL = "http://127.0.0.1:7184";
const wizardEnv = { ...fixtureEnv, AWS_ENDPOINT_URL: accountURL, AWS_ENDPOINT_URL_SSO_OIDC: portalURL,
  AWS_ENDPOINT_URL_SSO: portalURL, AWS_ENDPOINT_URL_STS: portalURL, AWS_ENDPOINT_URL_IAM_TOOLBOX: portalURL };
const wizardArgs = ["setup", "--no-browser", "--region", "us-west-2", "--data", join(work, "data"), "--source", repo,
  "--setup-addr", "127.0.0.1:7179"];
let wizard = null;
let starts = 0;
let account = null;
process.on("exit", () => {
  wizard?.kill("SIGKILL");
  account?.kill("SIGKILL");
});

// startProgram starts a program of the walk, writes its errors to log in the work directory, and returns its
// process and the first line of its output that matches ready.
function startProgram(file, args, env, log, ready) {
  const child = spawn(file, args, { cwd: repo, env, stdio: ["ignore", "pipe", "pipe"] });
  child.stderr.pipe(createWriteStream(join(work, log)));
  let printed = "";
  const line = new Promise((resolve, reject) => {
    child.stdout.on("data", (chunk) => {
      printed += chunk;
      const found = ready.exec(printed);
      if (found) resolve(found[0]);
    });
    child.once("exit", (status) => reject(new Error(`${file} stopped with status ${status}: ${printed}. ` +
      `Its log is ${log} in ${work}.`)));
  });
  return { child, line };
}

// The fixture account answers the calls of the AWS SDK for every start of the wizard.
const started = startProgram(fakeaccount, ["--addr", "127.0.0.1:7184"], fixtureEnv, "fakeaccount.log",
  /the fixture account answers at/);
account = started.child;
await started.line;

// startWizard starts the wizard and returns the address with the token that it prints.
function startWizard() {
  starts += 1;
  const { child, line } = startProgram(binary, wizardArgs, wizardEnv, `wizard-${starts}.log`,
    /http:\/\/127\.0\.0\.1:7179\/\?token=[0-9a-f]+/);
  wizard = child;
  return line;
}

// stopWizard stops the wizard as Ctrl+C does.
async function stopWizard() {
  if (wizard.exitCode !== null) return;
  const stopped = new Promise((resolve) => wizard.once("exit", resolve));
  wizard.kill("SIGINT");
  await stopped;
}

let address = await startWizard();
let token = new URL(address).searchParams.get("token");
const api = async (path) => (await fetch(new URL(path, address), { headers: { "X-Setup-Token": token } })).json();
// The wizard must use the stand-ins and need no AWS command line. With a real program, the walk stops here.
const checks = await api("/api/checks?target=aws");
if (checks.checks.some((check) => check.name === "aws")) {
  console.error("FAILED: the wizard checks for the AWS command line.");
  process.exit(1);
}
for (const name of ["tofu", "docker", "ops", "make", "pnpm"]) {
  const program = checks.checks.find((check) => check.name === name)?.detail ?? "";
  if (!program.endsWith(`fixtures/aws-account/${name}`)) {
    console.error(`FAILED: the wizard would run "${program}" for ${name}, not the stand-in.`);
    process.exit(1);
  }
}
// approveCode does what the person does in the browser: it opens the page of the code that the wizard shows.
const approveCode = async () => {
  const link = page.getByRole("link", { name: "Open the page again" });
  await link.waitFor({ timeout: 30000 });
  if ((await page.getByLabel("Code").textContent()) !== "WALK-CODE") problems.push("the wizard does not show the code");
  await fetch(await link.getAttribute("href"));
};

const browser = await chromium.launch();
const page = await browser.newPage({ viewport: { width: 1280, height: 860 } });
const problems = [];
// refusals is the number of answers 400 that the walk expects next: the browser logs each one as an error.
let refusals = 0;
page.on("console", (message) => {
  if (message.type() !== "error") return;
  if (refusals > 0 && message.text().includes("status of 400")) {
    refusals -= 1;
    return;
  }
  problems.push(`console error: ${message.text()}`);
});
page.on("pageerror", (error) => problems.push(`page error: ${error.message}`));
// The regions that the page asks the survey for, and the number of reads of the step Names and tags.
const surveyed = [];
let detailsReads = 0;
page.on("request", (request) => {
  if (request.url().endsWith("/api/aws/discover")) surveyed.push(JSON.parse(request.postData() ?? "{}").region);
  if (request.method() === "GET" && request.url().endsWith("/api/aws/details")) detailsReads += 1;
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
// fixtureCalls returns the calls of the AWS SDK so far, one line each, such as "ec2 DescribeVpcs region=us-west-2
// key=AKIA ...", with the kind of the key that signed it. The sign-in makes none, so the log may not exist yet.
const fixtureCalls = async () => {
  const text = await readFile(fixtureLog, "utf8").catch((error) => (error.code === "ENOENT" ? "" : Promise.reject(error)));
  return text.trim() === "" ? [] : text.trim().split("\n");
};
const checkPrivate = (where, text) => {
  for (const value of [tagValue, modelKey, "fixture-admin-password", "fixture-approver-password", "fixture-registry-token",
    ...portalSecrets]) {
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
await page.getByLabel(/^Profile/).selectOption("fixture-operator");
// The region of --region is the default of the sign-in (#218).
if (await page.getByLabel(/^Region(?! of)/).inputValue() !== "us-west-2") {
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

// The sign-in with IAM Identity Center: the start URL, the code on the page, the approval, the account and the role.
await page.getByRole("radio", { name: /^IAM Identity Center/ }).check({ force: true });
await page.getByLabel("Start URL of the access portal").fill("https://example.awsapps.com/start");
await page.getByLabel("Region of IAM Identity Center").fill("us-east-1");
await press("Sign in on the portal");
await approveCode();
await shoot("portal-code");
await page.getByLabel(/^Role/).waitFor({ timeout: 30000 });
if (await page.getByLabel(/^Account/).inputValue() !== "111122223333") problems.push("the account of the portal is not offered");
await page.getByLabel(/^Role/).selectOption("Operator");
const cache = page.getByRole("checkbox", { name: /Also keep this sign-in/ });
if (await cache.isChecked()) problems.push("the wizard keeps the sign-in for the AWS command line without being asked");
if ((await page.locator("main").textContent()).includes(portalSecrets[7])) problems.push("the page shows the address of the account");
await press("Use this role");
await page.getByRole("alert").filter({ hasText: /^Signed in at \d\d:\d\d as Operator in the account 111122223333\.$/ })
  .waitFor({ timeout: 30000 });
const signedInState = (await api("/api/state")).state;
if (signedInState.sign_in !== "portal" || signedInState.profile !== "" || signedInState.role !== "Operator") {
  problems.push(`the state after the sign-in on the portal is ${JSON.stringify(signedInState)}`);
}
const callsBeforePortal = (await fixtureCalls()).length;
// STS answered the sign-ins: first with the keys of the profile, then with those of the role of the portal.
if (sso.stsKeys[0] !== "AKIAWALKPROFILE00001" || sso.stsKeys.at(-1) !== portalSecrets[6]) {
  problems.push(`STS saw the keys ${sso.stsKeys.join(", ")}, want those of the profile, then those of the role`);
}
await shoot("portal-signed-in");
await press("Continue");

await heading("Choose the network of the control plane.", 120000);
const networks = await page.getByRole("radio").count();
const proposed = await page.locator(".choice", { has: page.locator(".tag", { hasText: "proposed" }) }).count();
if (networks !== 2) problems.push(`the page lists ${networks} choices, want the network of the fixture and a new network`);
if (proposed !== 1) problems.push(`${proposed} choices are marked as proposed, want 1`);
const regionField = page.getByLabel(/^Region(?! of)/);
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
// The step reads its details once: a second read that answers late would replace the choices of the person.
await page.waitForTimeout(500);
if (detailsReads !== 1) problems.push(`the step Names and tags read its details ${detailsReads} times, want 1`);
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
if ((await zones.and(page.getByRole("radio", { checked: true })).count()) !== 1) problems.push("no zone is chosen");
const details = await page.locator("main").textContent();
if (!details.includes("The rule names the tags example:owner")) problems.push("the page does not name the required tag");
// The tag policy of the organization says what it allows for the tag, and where AWS refuses another value (#221).
if (!details.includes("The tag policy of your organization allows *@example.com (* stands for any text). AWS refuses " +
  "another value on ec2:instance, kms:ALL_SUPPORTED.")) {
  problems.push("the step Names and tags does not show what the tag policy allows for example:owner");
}
if (sso.decoded === 0) problems.push("the refusal of the dry run was not decoded with STS");
// The class of the database follows the purpose of the environment: a test environment by default.
const purposes = page.getByRole("radiogroup", { name: "Environment for" });
if (!(await purposes.getByRole("radio", { name: /^Test/ }).isChecked())) {
  problems.push("a new environment is not a test environment by default");
}
for (const want of ["db.t4g.micro. The smaller class, for a test environment. 0.016 USD each hour, about 2.69 USD " +
  "each week.", "db.t4g.small. Twice the memory, for production. 0.032 USD each hour, about 5.38 USD each week.",
"The database starts with 20 GiB of storage, and RDS grows it by itself up to 100 GiB: 2.30 USD a month now, at " +
  "most 11.50 USD a month."]) {
  if (!details.includes(want)) problems.push(`the step Names and tags lacks "${want}"`);
}
const standby = page.getByRole("checkbox", { name: "A standby database in a second zone (Multi-AZ)" });
if (await standby.isChecked()) problems.push("a test environment gets a standby database by default");
await purposes.getByRole("radio", { name: /^Production/ }).check();
if (!(await standby.isChecked())) problems.push("production gets no standby database by default");
if (!(await page.locator("main").textContent()).includes("It adds about 6.07 USD each week to db.t4g.small")) {
  problems.push("the step Names and tags does not say what the standby adds to the price");
}
if ((await page.getByLabel("Days of automatic backups").inputValue()) !== "7") {
  problems.push("a new environment does not keep its backups for 7 days by default");
}
await page.getByLabel("Days of automatic backups").fill("14");
// A value that the tag policy refuses stops the step before anything is created, and the answer hides the value.
await page.getByLabel("example:owner").fill("owner@example.org");
refusals = 1;
await press("Continue");
const refusal = page.getByText(/does not allow the value of the tag example:owner/);
await refusal.waitFor({ timeout: 30000 });
if ((await refusal.textContent()).includes("owner@example.org")) problems.push("the refusal shows the value of the tag");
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
if (state.state.database_class !== "db.t4g.small" || state.state.backup_days !== 14 || state.state.multi_az !== true) {
  problems.push(`the wizard keeps ${state.state.database_class} for ${state.state.backup_days} days, want db.t4g.small for 14`);
}
for (const want of ["t4g.small", "auto scaling group of one", "db.t4g.small, the class for production",
  "which RDS grows by itself up to 100 GiB", "Storage of the database, 20 GiB gp3",
  "RDS keeps automatic backups for 14 days, with point-in-time restore",
  "with a standby in a second zone that takes over when the first fails (Multi-AZ)",
  "Storage of the database, 20 GiB gp3, Multi-AZ", "machine image and its snapshot",
  "Two names in example.com", "src-clanker.example.com", "Layer 00-bootstrap", "Images", "Log groups",
  "example:owner (values not shown)", "admits only the address ranges of the network and the access ranges " +
  "192.168.40.0/24", "The test from this machine: not reachable from this machine", "clanker_env=clanker",
  weekly, "US West (Oregon)", "What Create does", "Put the images of the application into the account", "111122223333",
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
const beforeCreate = await fixtureCalls();
// The one small call of each Bedrock model changes nothing either.
const reads = /^([a-z0-9-]+ (Describe|List|Get|Simulate|Head)[A-Za-z]*|ec2 RunInstances .*DryRun=true\S*|bedrock-runtime Converse|(ec2|ecs) (describe|list)-[a-z-]+|iam (get-role|simulate-principal-policy|list-roles|list-role-tags)|route53 (list-hosted-zones|get-hosted-zone|list-resource-record-sets)|ssm get-parameter|ec2 run-instances .*--dry-run|bedrock (list|get)-inference-profiles?|bedrock-runtime converse|service-quotas get-service-quota|elbv2 describe-load-balancers|eks list-clusters|cloudwatch get-metric-statistics|s3api (head-bucket|get-bucket-tagging)) /;
const converse = beforeCreate.filter((call) => call.startsWith("bedrock-runtime Converse")).length;
if (converse !== 2) problems.push(`the wizard called Converse ${converse} times, want once for each of the 2 models`);
for (const call of beforeCreate) {
  if (!reads.test(`${call} `)) problems.push(`the wizard made a call that is not a read before Create: aws ${call}`);
}

// The stand-in of ops fails once, so the first Create stops at the image of the core.
await press("Create");
const stopped = page.getByRole("heading", { level: 1, name: "The installation stopped." });
const finished = page.getByRole("heading", { level: 1, name: "Your control plane runs." });
await stopped.or(finished).waitFor({ timeout: 300000 });
if (await finished.isVisible()) {
  problems.push('the first Create did not stop: start the wizard with SRC_FIXTURE_FAIL="ops image create"');
} else {
  await shoot("create-stopped");
  const failedStep = await page.locator(".job-steps li.is-failed").textContent();
  if (failedStep !== "Make the machine image of the core") problems.push(`the failed step is "${failedStep}"`);
  // The failed step ends with the reason of the access denial, which names the statement, and hides the tag value.
  const stoppedLines = (await api("/api/state")).job.lines;
  const stoppedLog = stoppedLines.join("\n");
  for (const want of ["Why AWS denied access:",
    `AWS refused iam:PassRole (authorization ${deniedID} in us-east-1):`,
    "  explicit deny: iam:PassRole on arn:aws:iam::111122223333:role/vmimport",
    "    denied by statement DenyPassingTheImportRole of the service control policy p-walk1 attached to ou/o-walk/ou-walk-1",
    "  tags of the request (aws:RequestTag): example:owner=(hidden)", "aws:RequestedRegion=us-west-2"]) {
    if (!stoppedLog.includes(want)) problems.push(`the log of the failed Create lacks "${want}": start the wizard with SRC_FIXTURE_DENIED=${deniedID} and AWS_ENDPOINT_URL_IAM_TOOLBOX`);
  }
  if (stoppedLog.includes("198.51.100.77")) problems.push("the reason of the denial shows the source address");
  if (!(await page.locator(".log").textContent()).includes("denied by statement DenyPassingTheImportRole")) {
    problems.push("the page does not show the reason of the denial");
  }
  checkPrivate("the log of the failed Create", stoppedLog);
  // The link of the error names the region of the denial, which is not the region of the session.
  if (sso.details.join(",") !== `${deniedID} us-east-1`) problems.push(`the IAM toolbox got ${sso.details.join(", ")}`);
  if (!(await page.getByRole("button", { name: "Remove clanker" }).isDisabled())) {
    problems.push("Remove after a failed Create is possible without the name of the environment");
  }
  // The sign-in ends during Create again: the portal refuses its token after a few more credentials.
  sso.revokeAt = sso.credentials + 4;
  await press("Create again");
  await page.getByText("The AWS sign-in ended. The step waits.").waitFor({ timeout: 120000 });
  await shoot("sign-in-ended");
  await press("Sign in again");
  await approveCode();
}
await heading("Your control plane runs.", 300000);
await shoot("done");
await page.reload();
await heading("Your control plane runs.");
const done = await page.locator("main").textContent();
for (const want of ["http://127.0.0.1:7182", "admin@src-clanker-idp.example.com", "approver@src-clanker-idp.example.com",
  `${weekly} USD`, "sends you to the sign-in page of Keycloak", "Admin username", "Approver username"]) {
  if (!done.includes(want)) problems.push(`the page after Create lacks "${want}"`);
}
checkPrivate("the page after Create", done);
// Done fills a protected field with the password of each user of Keycloak, and Copy puts it on the clipboard. Copy
// waits until the page loaded the passwords.
await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
for (const [user, password] of [["admin", "fixture-admin-password"], ["approver", "fixture-approver-password"]]) {
  await page.getByRole("button", { name: `Copy password of the ${user}` }).click();
  await page.locator(`.password-row[data-user="${user}"]`).getByText("Copied.").waitFor();
  if ((await page.evaluate(() => navigator.clipboard.readText())) !== password) {
    problems.push(`Copy did not copy the password of the ${user}`);
  }
  const field = page.getByLabel(`Password of ${user}@src-clanker-idp.example.com`);
  if ((await field.getAttribute("type")) !== "password" || (await field.inputValue()) !== password) {
    problems.push(`Done does not hold the password of the ${user} in a protected field`);
  }
}
await page.getByRole("button", { name: "Show the password of the admin" }).click();
if ((await page.getByLabel("Password of admin@src-clanker-idp.example.com").getAttribute("type")) !== "text") {
  problems.push("Show does not show the password of the admin");
}
await shoot("done-passwords");
checkPrivate("the page with the passwords", await page.locator("main").textContent());
const installed = await api("/api/state");
if (installed.state.t3_approvers !== 2) problems.push(`the state has ${installed.state.t3_approvers} approvers, want 2`);
// The stand-in of tofu prints home.tfvars as a plan prints it.
if (!installed.job.lines.some((line) => line.trim() === "~ t3_approvers = 2")) {
  problems.push("Create did not give the home stack t3_approvers = 2");
}
if (!installed.job.lines.some((line) => line.includes("To copy the password of the admin: clanker password --env " +
  "clanker --user admin"))) {
  problems.push("the log of Create does not give the command of the password");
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
if (installed.job.steps.length !== 12 || installed.job.status !== "done") {
  problems.push(`the installation ended ${installed.job.status} with ${installed.job.steps.length} steps`);
}
checkPrivate("the log of Create", installed.job.lines.join("\n"));
checkPrivate("the state of the wizard", JSON.stringify(installed));
if (!installed.job.lines.some((line) => line.includes('"example:owner" = "(hidden)"'))) {
  problems.push("the log of Create does not show the tag hidden");
}

// A second run of the same checkout, in the start of the wizard that holds the sign-in: Change or upgrade… opens a new
// review at once, not the review of Create. It compares the record with the run, says that the run changes nothing,
// and names its button and the step after it Apply changes.
await press("Change or upgrade…");
await heading("This is what the run changes in your AWS account.", 60000);
const nothing = /^Everything\. The images of .* run, and the inputs are those of the last run: the run changes nothing/;
await page.getByText(nothing).waitFor({ timeout: 60000 });
const apply = page.getByRole("button", { name: "Apply changes", exact: true });
if (await apply.isDisabled()) problems.push("Apply changes is disabled on the review of the installation");
const again = await page.locator("main").textContent();
const applyTexts = ["What Apply changes does", "Apply changes shows each plan of the home stack before it applies it"];
for (const want of applyTexts) {
  if (!again.includes(want)) problems.push(`the review of the installation lacks "${want}"`);
}
const stepsAgain = await page.locator("#steps li").allTextContents();
if (!stepsAgain.includes("Apply changes") || stepsAgain.includes("Create")) {
  problems.push(`the steps of the review of the installation are ${stepsAgain.join(", ")}`);
}
const reviewedAgain = await api("/api/state");
if (reviewedAgain.upgrade !== true || reviewedAgain.review.length !== 1 || reviewedAgain.review[0].action !== "Keep") {
  problems.push(`the review of the installation is ${JSON.stringify(reviewedAgain.review)}`);
}
checkPrivate("the review of the installation", again);
await shoot("review-again");
// Back leads to the inputs of the run, and Continue to the review again.
await press("Back");
await heading("Choose the names and the tags.", 60000);
await press("Continue");
await heading("This is what the run changes in your AWS account.", 60000);
await page.getByText(nothing).waitFor({ timeout: 60000 });

// The step Network of the installation chooses the network of its home stack, also when the survey proposes another
// one, marks it, and refuses another one with the way to the removal (#227). The walk makes the survey propose a new
// network.
await page.route("**/api/aws/discover", async (route) => {
  const response = await route.fetch();
  const body = await response.json();
  body.placement = { ...body.placement, mode: "new", network_id: "" };
  await route.fulfill({ response, json: body });
});
await press("Back");
await heading("Choose the names and the tags.", 60000);
await press("Back");
await heading("Choose the language model of S.R.C.");
await press("Back");
await heading("Choose the network of the control plane.", 60000);
const usedChoice = page.getByRole("radio", { name: /used by this environment/ });
await usedChoice.waitFor({ timeout: 60000 });
if (!(await usedChoice.isChecked())) problems.push("the step Network does not choose the network of the installation");
if (!(await page.getByRole("radio", { name: /^A new network.*proposed/ }).isVisible())) {
  problems.push("the survey of the walk does not propose a new network");
}
if (!(await page.locator("main").textContent()).includes("The home stack of clanker is in the network vpc-f1c7e001 " +
  "of us-west-2. Apply changes keeps it")) {
  problems.push("the step Network does not say which network the installation uses");
}
const newNetwork = page.getByRole("radio", { name: /^A new network/ });
if (await newNetwork.isEnabled()) {
  await newNetwork.check({ force: true });
  if (!(await page.getByRole("button", { name: "Use a new network", exact: true }).isDisabled()) ||
    !(await page.locator("main").textContent()).includes("Another network would replace the core, the database and " +
      "the load balancer")) {
    problems.push("the step Network lets the installation move to a new network, or does not say why not");
  }
  // Remove… leads to the removal, and Back from there to the step Network.
  await press("Remove…");
  await heading("Remove S.R.C. from your AWS account.");
  await press("Back");
  await heading("Choose the network of the control plane.", 60000);
  await usedChoice.check({ force: true });
}
await page.unroute("**/api/aws/discover");
await shoot("network-of-the-installation");
await page.getByText("Path from this machine:").waitFor({ timeout: 30000 });
await page.getByRole("button", { name: /^Use this network/ }).click();
await heading("Choose the language model of S.R.C.");
await page.getByLabel("Model of the Author, the Investigator and the Reviewer").waitFor({ timeout: 30000 });
await press("Check the models and continue");
await heading("Choose the names and the tags.", 60000);
// The first state that the review reads lacks the check of the account. The review checks it again and draws the
// result, with no Back and Continue (#227).
let withheld = 0;
await page.route("**/api/state*", async (route) => {
  const response = await route.fetch();
  const body = await response.json();
  if (withheld === 0 && (body.review ?? []).length > 0 && body.preflight) {
    withheld += 1;
    body.preflight = null;
  }
  await route.fulfill({ response, json: body });
});
await press("Continue");
await heading("This is what the run changes in your AWS account.", 60000);
await page.getByText(nothing).waitFor({ timeout: 60000 });
for (let tries = 0; tries < 100 && (await apply.isDisabled()); tries++) await page.waitForTimeout(100);
if (withheld !== 1) problems.push(`the walk withheld the check of the account ${withheld} times, want 1`);
if (await apply.isDisabled()) problems.push("Apply changes stays disabled after the check of the account arrived");
await page.unroute("**/api/state*");

// restart starts the wizard again and opens its new address. The sign-in on the portal ends with the last start.
const restart = async () => {
  await stopWizard();
  address = await startWizard();
  token = new URL(address).searchParams.get("token");
  await page.goto(address);
};
const signInBanner = "Sign in to AWS again";

// A new start while the dashboard does not answer: the page of the control plane says so and what to check, with no
// AWS sign-in, and shows the passwords.
dashboard.up = false;
await restart();
await heading("Your control plane does not answer.");
await page.waitForFunction(() => document.querySelector('.password-row[data-user="admin"] input')?.value !== "");
const down = await page.locator("main").textContent();
for (const want of ["This machine got no answer from http://127.0.0.1:7182/healthz: the load balancer answered HTTP " +
  "503.", "The private path from this machine into the network, which the installer tested",
  "The address of the dashboard, http://127.0.0.1:7182: its name must lead to the load balancer"]) {
  if (!down.includes(want)) problems.push(`the page of a control plane that does not answer lacks "${want}"`);
}
if (down.includes(signInBanner)) problems.push("the page of the control plane asks for an AWS sign-in");
checkPrivate("the page of the control plane", down);
await shoot("control-plane-down");
// Check again asks the dashboard again, which now answers and names its release.
dashboard.up = true;
dashboard.release = "v0.0.0-walk";
await press("Check again");
await heading("Your control plane runs.");
const up = await page.locator("main").textContent();
if (!up.includes("Release of the control planev0.0.0-walk")) {
  problems.push("the page does not show the release that the dashboard names");
}
if (up.includes(signInBanner)) problems.push("the page of the control plane asks for an AWS sign-in");
const restarted = await api("/api/state");
if (restarted.signed_in || restarted.dashboard_url !== dashboard.url || !restarted.dashboard_up ||
  restarted.dashboard_version !== "v0.0.0-walk") {
  problems.push(`after a new start the state has signed_in ${restarted.signed_in}, dashboard ` +
    `${restarted.dashboard_url} up ${restarted.dashboard_up} release ${restarted.dashboard_version}`);
}
// Open the dashboard opens it in a new window, and the wizard stays.
const [opened] = await Promise.all([page.waitForEvent("popup"),
  page.getByRole("link", { name: "Open the dashboard" }).click()]);
await opened.waitForLoadState();
if (opened.url() !== `${dashboard.url}/`) problems.push(`Open the dashboard opened ${opened.url()}`);
await opened.close();
await shoot("control-plane");

// Change or upgrade… asks for the sign-in. Back returns to the page of the control plane; after the sign-in on the
// portal, the wizard goes on to the review of the run, not to the steps of a first installation.
await press("Change or upgrade…");
await heading("Sign in to your AWS account.");
await page.getByText("After the sign-in, the wizard goes on to the review of the change.").waitFor();
await press("Back");
await heading("Your control plane runs.");
await press("Change or upgrade…");
await heading("Sign in to your AWS account.");
if (!(await page.getByRole("radio", { name: /^IAM Identity Center/ }).isChecked())) {
  problems.push("the sign-in after a new start does not propose the way of the last sign-in");
}
await press("Sign in on the portal");
await approveCode();
await page.getByLabel(/^Role/).waitFor({ timeout: 30000 });
await press("Use this role");
await heading("This is what the run changes in your AWS account.", 60000);
await page.getByText(nothing).waitFor({ timeout: 60000 });
if (await apply.isDisabled()) problems.push("Apply changes is disabled on the review after the sign-in");
await shoot("review-after-sign-in");

// Another new start: Remove… asks for the sign-in, here with the profile, then goes on to the removal.
await restart();
await heading("Your control plane runs.");
const callsBeforeProfile = (await fixtureCalls()).length;
await press("Remove…");
await heading("Sign in to your AWS account.");
await page.getByText("After the sign-in, the wizard goes on to the removal.").waitFor();
await page.getByRole("radio", { name: /^A profile on this machine/ }).check({ force: true });
await page.getByLabel(/^Profile/).selectOption("fixture-operator");
await press("Sign in");
await heading("Remove S.R.C. from your AWS account.", 30000);
await shoot("remove");

const remove = page.getByRole("button", { name: "Remove clanker" });
if (!(await remove.isDisabled())) problems.push("Remove is possible without the name of the environment");
// A final snapshot of the database is the default, with its price.
if (!(await page.getByRole("checkbox", { name: "Keep a final snapshot of the database" }).isChecked())) {
  problems.push("Remove does not keep a final snapshot of the database by default");
}
if (!(await page.locator("main").textContent()).includes("It costs 0.095 USD per GiB each month: at most 1.90 USD a " +
  "month for the 20 GiB that the database starts with")) {
  problems.push("Remove does not say what a final snapshot costs");
}
// Typing keeps the focus in the field, and the button follows the text.
const confirm = page.getByLabel("Name of the environment");
await confirm.pressSequentially("clanker");
if (!(await confirm.evaluate((input) => input === document.activeElement))) problems.push("the field lost the focus while typing");
if (await remove.isDisabled()) problems.push("Remove stays disabled with the name of the environment");
await remove.click();
await heading("S.R.C. is removed from your AWS account.", 300000);
await shoot("removed");
const removed = await api("/api/state");
if (removed.job.steps.length !== 10 || removed.state.installed) {
  problems.push(`the removal ended with ${removed.job.steps.length} steps and installed=${removed.state.installed}`);
}
if (!removed.job.lines.some((line) => line.startsWith("Nothing is left"))) problems.push("the removal did not check what is left");
const removal = removed.job.plans.map((plan) => `${plan.title}: ${plan.add}/${plan.change}/${plan.destroy}`);
if (removal.join(", ") !== "removal: 0/0/1") problems.push(`the plans of Remove are ${removal.join(", ")}`);
if (!(await page.locator("main").textContent()).includes("Plans of the home stack")) {
  problems.push("the page of the removal does not show the plan of the home stack");
}
if (!removed.job.lines.some((line) => /^The final snapshot clanker-clanker-core-final-\d{8}-\d{6} keeps the database/.test(line))) {
  problems.push("the removal did not take the final snapshot of the database");
}
checkPrivate("the log of Remove", removed.job.lines.join("\n"));

await browser.close();
health.close();
identityCenter.close();
await stopWizard();
account.kill("SIGINT");
if (sso.signIns !== 3) problems.push(`the person signed in ${sso.signIns} times on the portal, want 3`);

// No launch: every call of RunInstances is a dry run.
const calls = await fixtureCalls();
if (calls.slice(callsBeforePortal, callsBeforeProfile).some((call) => call.includes(" key=AKIA"))) {
  problems.push("a call after the sign-in on the portal names a profile or is signed with its long-term keys");
}
for (const call of calls) {
  const launch = call.startsWith("ec2 RunInstances ");
  if (launch && !call.includes("DryRun=true")) problems.push(`a launch: ${call}`);
  // A participant of a shared network cannot use the default group of its owner.
  if (launch && call.includes("SubnetId=") && !call.includes("SecurityGroupId.1=")) {
    problems.push(`a dry run in a subnet of the shared network without a group of this account: ${call}`);
  }
  checkPrivate("a call of the AWS SDK", launch ? "" : call);
}

if (problems.length > 0) {
  console.error(`FAILED:\n${problems.join("\n")}`);
  process.exit(1);
}
console.log("RESULT: the wizard signed in with the region of --region and showed the result of Sign in again, " +
  "signed in with IAM Identity Center on the portal with the code that the page showed, without the profile, " +
  "waited in Create again when the sign-in ended and went on after a new sign-in, " +
  `surveyed the fixture account with ${beforeCreate.length} calls that read, offered the network that another account ` +
  "shares with no router of this account, warned that this machine does not reach it and let the person go on with " +
  "an access range, checked the required tags without the default group of the owner and decoded the refusal " +
  "with STS, chose " +
  "Amazon Bedrock after one call of each model, blocked Create while a subnet had too few free addresses and " +
  "allowed it after Check again, stopped " +
  "Create at the image of the core with the reason of the access denial, went on from there, reached Keycloak through the stand-in of the load balancer, " +
  "created the control plane with the stand-ins in 12 steps, " +
  "kept Done after a reload, filled and copied the passwords of the two users there, showed that a second run of the same checkout changes nothing under Apply changes, " +
  "started again with no sign-in on the page of the control plane, said that the dashboard did not answer and found " +
  "it after Check again with its release, opened it, went on to the review after the sign-in of Change or upgrade… " +
  "and to the removal after the sign-in of Remove… in another new start, " +
  "removed it in 10 steps, and showed no private value");
