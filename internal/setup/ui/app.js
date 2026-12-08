// The first-run wizard. The server holds the state; this file draws the current step.

const TOKEN_KEY = "clanker.setup.token";
const fromUrl = new URLSearchParams(window.location.search).get("token");
if (fromUrl) {
  window.sessionStorage.setItem(TOKEN_KEY, fromUrl);
  window.history.replaceState(null, "", window.location.pathname);
}
const token = window.sessionStorage.getItem(TOKEN_KEY) ?? "";

const main = document.getElementById("main");
const stepList = document.getElementById("steps");

const STEPS = [
  { id: "target", title: "Where to run" },
  { id: "checks", title: "Check this machine" },
  { id: "key", title: "Language model", except: ["aws", "gcp"] },
  { id: "signin", title: "Sign in", only: "aws" },
  { id: "gcp-signin", title: "Sign in", only: "gcp" },
  { id: "project", title: "Project", only: "gcp" },
  { id: "survey", title: "Survey", only: "gcp" },
  { id: "gcp-place", title: "Network", only: "gcp" },
  { id: "where", title: "Network", only: "aws" },
  // On AWS the model comes after the network: Amazon Bedrock answers in the region of it.
  { id: "key", title: "Language model", only: "aws" },
  { id: "details", title: "Names and tags", only: "aws" },
  { id: "review", title: "Review" },
  { id: "create", title: "Create" },
  { id: "handover", title: "Hand over", only: "local" },
  { id: "done", title: "Done", only: "aws" },
  { id: "gcp-done", title: "Done", only: "gcp" },
];

let view = null;
let step = "target";
let message = null;
let timer = null;
const form = { target: "", env: "clanker", operator: "", t3Approvers: 1, packs: [], key: "", model: "",
  local: null,
  bedrock: null, heavy: "", light: "", profile: "", profiles: null, region: null,
  way: "", portals: [], environment: false, startURL: "", portalRegion: "", accounts: undefined, account: "",
  roles: null, role: "", cache: false,
  checks: null, found: null, surveying: false, place: "", reach: {}, access: null, newAccess: "",
  details: null, zone: "", tags: [], newTag: "", fromCheckout: false, checkout: "", nanos: "", databaseClass: "",
  backupDays: 7, multiAZ: false, multiAZChosen: false, confirm: "", finalSnapshot: true, downgrade: false,
  gcpProjects: null, gcpProject: "", gcpProjectsError: "", gcpRegion: "", gcpCheckModel: false, gcpReport: null,
  gcpSurveying: false, gcpPlace: null, gcpConfirm: "", gcpFinalBackup: true };

async function call(method, path, body) {
  const response = await fetch(path, {
    method,
    headers: { "X-Setup-Token": token, "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const data = await response.json().catch(() => ({}));
  if (!response.ok) {
    const error = new Error(data.error ?? `the request failed with HTTP ${response.status}`);
    error.status = response.status;
    throw error;
  }
  return data;
}

function el(tag, attributes = {}, ...children) {
  const node = document.createElement(tag);
  for (const [name, value] of Object.entries(attributes)) {
    if (name === "class") node.className = value;
    else if (name.startsWith("on")) node.addEventListener(name.slice(2), value);
    else if (value === true) node.setAttribute(name, "");
    else if (value !== false && value !== null && value !== undefined) node.setAttribute(name, value);
  }
  for (const child of children.flat()) {
    if (child === null || child === undefined || child === false) continue;
    node.append(child instanceof Node ? child : document.createTextNode(String(child)));
  }
  return node;
}

const visibleSteps = () => STEPS.filter((item) => (!item.only || item.only === targetOf()) &&
  ![item.except].flat().includes(targetOf()));
const targetOf = () => form.target || view?.state.target || "";
const jobRunning = () => view?.job?.status === "running";

function go(next) {
  step = next;
  message = null;
  rechecked = false;
  if (next === "done") forgetPasswords();
  draw();
}

function fail(error) {
  message = { kind: "error", text: error.message };
  draw();
}

// refresh reads the state. fresh checks the control plane on AWS again: without it, the server answers with its
// check of the last seconds.
async function refresh(fresh = false) {
  view = await call("GET", fresh ? "/api/state?fresh=1" : "/api/state");
  document.getElementById("version").textContent = view.version;
}

function watchJob(onDone) {
  window.clearInterval(timer);
  timer = window.setInterval(async () => {
    try {
      await refresh();
    } catch (error) {
      window.clearInterval(timer);
      fail(error);
      return;
    }
    if (!jobRunning()) {
      window.clearInterval(timer);
      if (view.job?.status === "done" && onDone) await onDone();
    }
    draw();
  }, 1500);
}

function drawSteps() {
  const list = visibleSteps();
  const current = list.findIndex((item) => item.id === step);
  stepList.replaceChildren(...list.map((item, index) => el("li", {
    class: index < current ? "is-done" : index === current ? "is-current" : "",
    "aria-current": index === current ? "step" : null,
  }, item.id === "create" ? runLabel() : item.title)));
}

// runLabel names the button of the review and the step after it: Create for a first
// installation, Apply changes for a run on an installation on AWS that exists.
const runLabel = () => (view?.upgrade ? "Apply changes" : "Create");

function notice() {
  if (!message) return null;
  return el("div", { class: `notice notice-${message.kind}`, role: "alert" }, message.text);
}

function jobBlock() {
  const job = view?.job;
  if (!job) return null;
  return el("div", { class: "block" },
    job.status === "running" ? el("p", {}, el("span", { class: "spinner" }), "Working…") : null,
    job.status === "running" && job.total > 0 ? el("p", { class: "progress" },
      el("progress", { value: job.completed, max: job.total, "aria-label": "Download" }),
      `${gigabytes(job.completed)} of ${gigabytes(job.total)} GB`) : null,
    job.lines.length > 0 ? el("div", { class: "log", tabindex: "0" }, job.lines.slice(-400).join("\n")) : null,
    job.status === "failed" ? el("div", { class: "notice notice-error", role: "alert" },
      el("strong", {}, "This step failed."), job.error) : null);
}

const gigabytes = (bytes) => (bytes / 1e9).toFixed(1);

function buttons(...items) {
  return el("div", { class: "btn-row" }, items);
}

function button(label, kind, onclick, disabled = false) {
  return el("button", { type: "button", class: `btn-${kind}`, onclick, disabled }, label);
}

// ---------------------------------------------------------------- 1. where to run

function choice(value, title, text, disabledNote) {
  const selected = form.target === value;
  return el("label", { class: `choice${selected ? " is-selected" : ""}${disabledNote ? " is-disabled" : ""}` },
    el("input", { type: "radio", name: "target", value, checked: selected, disabled: Boolean(disabledNote),
      onchange: () => { form.target = value; draw(); } }),
    el("span", { class: "choice-title" }, title, disabledNote ? el("span", { class: "tag" }, disabledNote) : null),
    el("span", { class: "choice-text" }, text));
}

const APPROVERS_LABEL = "People who must approve a high-risk (T3) change";
const approversText = (count) => (count === 1 ? "1 person" : `${count} people`);

// The number of approvers of a high-risk change. The first start of the control plane
// writes it into its runbooks repository, so an environment that exists keeps its number.
function approversChoice(count, title, text, fixed) {
  const selected = form.t3Approvers === count;
  return el("label", { class: `choice${selected ? " is-selected" : ""}${fixed ? " is-disabled" : ""}` },
    el("input", { type: "radio", name: "t3-approvers", value: String(count), checked: selected, disabled: fixed,
      onchange: () => { form.t3Approvers = count; draw(); } }),
    el("span", { class: "choice-title" }, title),
    el("span", { class: "choice-text" }, text));
}

function approversBlock() {
  const fixed = Boolean(view?.state.deployed || (form.target === "aws" && view?.state.installed));
  return [
    el("h2", {}, APPROVERS_LABEL),
    el("div", { class: "choices", role: "radiogroup", "aria-label": APPROVERS_LABEL },
      approversChoice(1, "1 person", "You approve a high-risk change alone, and a runbook run that you ask for.",
        fixed),
      approversChoice(2, "2 people", "A second person must approve each high-risk change too, and another person " +
        "approves each runbook run that you ask for.", fixed)),
    el("p", { class: "help" }, "One approver lets you apply a high-risk change alone; two approvers catch more " +
      "mistakes, but a second person must be there to approve. ", fixed
      ? "This environment keeps the number it started with: the runbooks repository of the control plane holds it."
      : "The control plane keeps this number in its runbooks repository from its first start."),
  ];
}

// The application packs that the local target starts with: one or more. The first one that
// asks for no host name of its own answers at localhost:8088, each other one at its own host
// name. An environment that runs keeps its packs; the dashboard adds and removes them.
function packChoice(pack, fixed) {
  const selected = form.packs.includes(pack.name);
  return el("label", { class: `choice${selected ? " is-selected" : ""}${fixed ? " is-disabled" : ""}` },
    el("input", { type: "checkbox", name: "packs", value: pack.name, checked: selected, disabled: fixed,
      onchange: () => {
        form.packs = selected ? form.packs.filter((name) => name !== pack.name) : [...form.packs, pack.name];
        draw();
      } }),
    el("span", { class: "choice-title" }, pack.title),
    el("span", { class: "choice-text" }, pack.description));
}

function packsBlock() {
  const fixed = Boolean(view?.state.deployed);
  const packs = view?.packs || [];
  return [
    el("h2", {}, "Applications"),
    el("div", { class: "choices", role: "group", "aria-label": "Applications" },
      ...packs.map((pack) => packChoice(pack, fixed))),
    el("p", { class: "help" }, fixed
      ? "This environment keeps its applications. Add or remove one in the dashboard."
      : "Choose one or more. The first one answers at localhost:8088; each other one answers at " +
        "its own name, such as nginx.127-0-0-1.sslip.io:8088. You can add or remove one later in " +
        "the dashboard."),
  ];
}

function drawTarget() {
  return [
    el("h1", {}, "Where do you want S.R.C. to run?"),
    el("p", { class: "lead" }, "S.R.C. has two parts: the control plane, which finds the work and " +
      "asks you, and the environment that it looks after. This wizard prepares the home of the " +
      "control plane. The control plane then proposes the first deployment, and you approve it."),
    el("div", { class: "choices", role: "radiogroup", "aria-label": "Target" },
      choice("local", "This machine", "A Kubernetes cluster in Docker, with the example application. " +
        "Free. Good for a first look."),
      choice("aws", "Your AWS account", "A unikernel on one small virtual machine, in a private " +
        "network of your account, with a small PostgreSQL database. The wizard signs in to AWS " +
        "as you, reads your account, shows what S.R.C. creates there and its price, and " +
        "creates it when you press Create."),
      choice("gcp", "Your Google Cloud project", "The wizard signs in to Google Cloud as you, with no gcloud " +
        "command line, and lists the projects that you can see. You choose the project of the control plane. " +
        "The wizard does not create the control plane there yet."),
      choice("azure", "Azure", "The stacks exist and are validated. The wizard does not set up " +
        "this cloud yet.", "not yet")),
    form.target === "aws" || form.target === "gcp" ? el("label", { class: "field" }, "Name of the environment",
      el("input", { type: "text", value: form.env, autocomplete: "off", spellcheck: "false",
        oninput: (event) => { form.env = event.target.value; } }),
      el("span", { class: "help" }, "3 to 24 lowercase letters, digits or hyphens. It becomes part " +
        "of the names of the resources.")) : null,
    form.target === "local" ? el("label", { class: "field" }, "Your name",
      el("input", { type: "text", value: form.operator, autocomplete: "name", maxlength: "60",
        oninput: (event) => { form.operator = event.target.value; } }),
      el("span", { class: "help" }, "The dashboard shows this name when you approve a change. " +
        "It stays on this machine.")) : null,
    form.target === "local" || form.target === "aws" ? approversBlock() : null,
    form.target === "local" ? packsBlock() : null,
    notice(),
    buttons(button("Continue", "primary", async () => {
      try {
        await call("POST", "/api/target", { target: form.target, env: form.env, operator: form.operator,
          t3_approvers: form.t3Approvers, packs: form.target === "local" ? form.packs : [] });
        form.checks = null;
        await refresh();
        go("checks");
      } catch (error) { fail(error); }
    }, !["local", "aws", "gcp"].includes(form.target) ||
      (form.target === "local" && form.packs.length === 0))),
  ];
}

// ---------------------------------------------------------------- 2. checks

async function loadChecks() {
  try {
    form.checks = await call("GET", `/api/checks?target=${targetOf()}`);
  } catch (error) { fail(error); return; }
  draw();
}

function drawChecks() {
  if (form.checks === null) {
    loadChecks();
    return [el("h1", {}, "Checking this machine"), el("p", {}, el("span", { class: "spinner" }), "Looking…")];
  }
  const { checks, ready } = form.checks;
  return [
    el("h1", {}, ready ? "This machine is ready." : "This machine needs a few things first."),
    el("p", { class: "lead" }, CHECKS_LEAD[targetOf()] ?? CHECKS_LEAD.local),
    el("table", {},
      el("thead", {}, el("tr", {}, el("th", {}, "Needed"), el("th", {}, "For"), el("th", {}, "Status"))),
      el("tbody", {}, checks.map((check) => el("tr", {},
        el("td", {}, el("code", {}, check.name)),
        el("td", {}, check.why),
        el("td", { class: check.ok ? "ok" : "bad" }, check.ok ? "Found" : `${check.detail}. `,
          check.ok ? null : el("code", {}, check.fix)))))),
    notice(),
    buttons(
      button("Back", "secondary", () => go("target")),
      ready ? null : button("Check again", "secondary", () => { form.checks = null; draw(); }),
      button("Continue", "primary", () => go(AFTER_CHECKS[targetOf()] ?? "key"), !ready)),
  ];
}

const CHECKS_LEAD = {
  aws: "For AWS, the wizard calls AWS itself with your own sign-in. It needs no AWS command line and stores no credential.",
  gcp: "For Google Cloud, the wizard calls Google itself with your own sign-in. It needs no gcloud command line. It " +
    "needs the OAuth client of S.R.C. on this machine.",
  local: "The local target runs everything in Docker on this machine.",
};

const AFTER_CHECKS = { aws: "signin", gcp: "gcp-signin" };

// ---------------------------------------------------------------- 3. language model

const MODELS = {
  bedrock: "Amazon Bedrock in this account",
  live: "A hosted key",
  local: "A model on this machine",
};
const LOCAL_LIMITS = "In our evals, this model explained changes and diagnosed incidents as well as " +
  "the hosted models. As the Author it scored 0.85 and 0.80 against 0.92 and 1.00, and as the " +
  "Reviewer it copied a secret into its answer in 1 of 15 runs. Use a hosted model for the Author " +
  "and the Reviewer when the environment matters.";

function modelChoice(value, text, disabledNote) {
  const selected = form.model === value;
  return el("label", { class: `choice${selected ? " is-selected" : ""}${disabledNote ? " is-disabled" : ""}` },
    el("input", { type: "radio", name: "model", value, checked: selected, disabled: Boolean(disabledNote),
      onchange: () => { form.model = value; message = null; draw(); } }),
    el("span", { class: "choice-title" }, MODELS[value]),
    [text].flat().map((part) => el("span", { class: "choice-text" }, part)),
    disabledNote ? el("span", { class: "choice-text" }, disabledNote) : null);
}

async function loadLocalModel() {
  try {
    form.local = await call("GET", "/api/model/local");
  } catch (error) { fail(error); return; }
  draw();
}

function localModelBlock() {
  if (form.local === null) {
    loadLocalModel();
    return el("p", { class: "block" }, el("span", { class: "spinner" }), "Checking this machine…");
  }
  return [
    el("h2", {}, "What the model on this machine needs"),
    el("table", {},
      el("thead", {}, el("tr", {}, el("th", {}, "Needed"), el("th", {}, "For"), el("th", {}, "Status"))),
      el("tbody", {}, form.local.checks.map((check) => el("tr", {},
        el("td", {}, check.name),
        el("td", {}, check.why),
        el("td", { class: check.ok ? "ok" : "bad" }, check.ok ? check.detail : `${check.detail}. ${check.fix}`))))),
    form.local.present ? null : el("p", { class: "help" }, `The wizard downloads ${form.local.model} through ` +
      "Ollama. A download that stops continues where it stopped."),
    view.job?.name === "model" ? jobBlock() : null,
  ];
}

// The roles that draft and review get the first model; Triage and the Explainer the second.
const HEAVY_ROLES = ["author", "investigator", "reviewer"];
const LIGHT_ROLES = ["triage", "explainer"];

async function loadBedrock() {
  try {
    const found = await call("GET", "/api/aws/bedrock");
    const ids = found.profiles.map((profile) => profile.id);
    const pick = (role) => [view.state.bedrock_models?.[role], found.defaults[role]]
      .find((id) => ids.includes(id)) ?? "";
    form.heavy = pick("author");
    form.light = pick("explainer");
    form.bedrock = found;
  } catch (error) { form.bedrock = { failed: true }; fail(error); return; }
  draw();
}

function profileField(label, value, onchange) {
  return el("label", { class: "field" }, label,
    el("select", { onchange: (event) => { onchange(event.target.value); draw(); } },
      value === "" ? el("option", { value: "", selected: true }, "Choose a model") : null,
      form.bedrock.profiles.map((profile) => el("option", { value: profile.id, selected: profile.id === value },
        `${profile.name} (${profile.id})`))));
}

// budgetNote says which daily limit stops the calls of the chosen models.
function budgetNote() {
  const unpriced = [...new Set([form.heavy, form.light])]
    .filter((id) => id !== "" && !form.bedrock.priced.includes(id));
  if (unpriced.length === 0) return el("p", { class: "help" }, "S.R.C. stops the model calls of a day at 5 USD at list price.");
  return el("div", { class: "notice notice-warning" }, `S.R.C. has no price for ${unpriced.join(" and ")}, so the ` +
    "model calls of a day stop at 5 million tokens of it, not at 5 USD.");
}

function bedrockBlock() {
  if (form.bedrock === null) {
    loadBedrock();
    return el("p", { class: "block" }, el("span", { class: "spinner" }),
      `Reading the inference profiles of Amazon Bedrock in ${view.state.region}…`);
  }
  if (form.bedrock.failed) {
    return buttons(button("Read the profiles again", "secondary", () => { form.bedrock = null; message = null; draw(); }));
  }
  if (form.bedrock.profiles.length === 0) {
    return el("div", { class: "notice notice-warning" },
      `Amazon Bedrock has no active inference profile in ${form.bedrock.region} for this account.`);
  }
  return [
    profileField("Model of the Author, the Investigator and the Reviewer", form.heavy, (id) => { form.heavy = id; }),
    profileField("Model of Triage and the Explainer", form.light, (id) => { form.light = id; }),
    budgetNote(),
    el("p", { class: "help" }, `The inference profiles of Amazon Bedrock in ${form.bedrock.region}, those of ` +
      "Anthropic first. Continue calls each chosen model once with your sign-in, with a few tokens, to check " +
      "that this account has access. It changes nothing."),
    view.job?.name === "model" ? jobBlock() : null,
  ];
}

function bedrockModels() {
  const models = {};
  for (const role of HEAVY_ROLES) models[role] = form.heavy;
  for (const role of LIGHT_ROLES) models[role] = form.light;
  return models;
}

function hostedKeyBlock() {
  const where = targetOf() === "aws"
    ? "The wizard holds it in memory. Create writes it to home.tfvars on this machine, readable " +
      "only by you, and to an encrypted parameter in your AWS account that only the control plane " +
      "can read."
    : "The wizard saves it in the data directory on this machine, readable only by you.";
  return el("label", { class: "field" }, "OpenRouter API key",
    el("input", { type: "password", autocomplete: "off", spellcheck: "false", placeholder: "sk-or-…",
      value: form.key, oninput: (event) => { form.key = event.target.value; } }),
    el("span", { class: "help" }, where));
}

function modelButton() {
  const busy = jobRunning();
  if (form.model === "live") return button("Save the key and continue", "primary", saveModel, busy);
  if (form.model === "bedrock") {
    return button("Check the models and continue", "primary", saveModel,
      busy || form.bedrock?.profiles === undefined || form.heavy === "" || form.light === "");
  }
  if (form.model !== "local") return button("Continue", "primary", saveModel, true);
  if (form.local === null || !form.local.ready) {
    return button("Check again", "secondary", () => { form.local = null; draw(); }, form.local === null);
  }
  return button(form.local.present ? "Use this model and continue" : "Download the model and continue",
    "primary", saveModel, busy);
}

function drawKey() {
  const aws = targetOf() === "aws";
  if (form.model === "") form.model = view.state.key_choice || (aws ? "bedrock" : "");
  if (aws && form.model === "local") form.model = "";
  if (!aws && form.model === "bedrock") form.model = "";
  return [
    el("h1", {}, "Choose the language model of S.R.C."),
    el("p", { class: "lead" }, "The model drafts changes and writes the summaries. It gets no cloud " +
      "credential."),
    el("div", { class: "choices choices-list", role: "radiogroup", "aria-label": "Language model" },
      aws ? modelChoice("bedrock", `The control plane calls Amazon Bedrock in ${view.state.region} with the role of ` +
        "its instance, and needs no key. Bedrock bills each token to this account. S.R.C. stops the calls of a day " +
        "at 5 USD for a model whose price it knows, and at 5 million tokens for another model.") : null,
      modelChoice("live", "An OpenRouter key. S.R.C. chooses a hosted model for each role, and stops " +
        "at 5 USD each day."),
      modelChoice("local", ["Ollama runs qwen3.8:27b on this machine. It needs no key, and no text " +
        "leaves the machine. It needs 32 GB of memory and about 18 GB of disk.", LOCAL_LIMITS],
        aws ? "A control plane on AWS cannot reach a model on this machine." : null)),
    form.model === "bedrock" ? bedrockBlock() : null,
    form.model === "live" ? hostedKeyBlock() : null,
    form.model === "local" ? localModelBlock() : null,
    notice(),
    buttons(button("Back", "secondary", () => go(aws ? "where" : "checks"), jobRunning()), modelButton()),
  ];
}

const afterModel = () => go(targetOf() === "aws" ? "details" : "review");

async function saveModel() {
  try {
    const body = form.model === "bedrock" ? { choice: form.model, models: bedrockModels() }
      : { choice: form.model, key: form.key };
    const { started } = await call("POST", "/api/model", body);
    form.key = "";
    await refresh();
    if (!started) { afterModel(); return; }
    draw();
    watchJob(async () => { form.local = null; afterModel(); });
  } catch (error) { fail(error); }
}

// A state from before the choice existed has no number: the wizard then does not know it.
function approversFact() {
  const count = view.state.t3_approvers;
  return count ? el("div", {}, el("dt", {}, APPROVERS_LABEL), el("dd", {}, approversText(count))) : null;
}

function modelFact() {
  return el("dl", { class: "facts" },
    el("div", {}, el("dt", {}, "Language model"), el("dd", {}, MODELS[view.state.key_choice] ?? "Not chosen")),
    approversFact());
}

// ---------------------------------------------------------------- 4. sign in

// The ways to sign in. The wizard keeps a sign-in with IAM Identity Center or with the keys
// of the environment in memory only; a profile stays in the AWS configuration.
const WAYS = { portal: "portal", profile: "profile", environment: "environment" };

async function loadProfiles() {
  try {
    const found = await call("GET", "/api/aws/profiles");
    form.profiles = found.profiles;
    form.portals = found.portals;
    form.environment = found.environment;
    form.profile = view.state.profile || form.profiles[0] || "";
    const portal = view.state.portal ?? form.portals[0];
    form.startURL = portal?.start_url ?? "";
    form.portalRegion = portal?.region ?? "";
    form.way = view.state.sign_in || (form.profiles.length > 0 && form.portals.length === 0 ? WAYS.profile : WAYS.portal);
  } catch (error) { form.profiles = []; form.portals = []; fail(error); return; }
  draw();
}

// The role of an assumed-role ARN is its middle part; a user ARN ends with the user.
function roleOf(principal) {
  const parts = principal.split("/");
  return principal.includes(":assumed-role/") && parts.length >= 3 ? parts[parts.length - 2] : parts[parts.length - 1];
}

const clock = () => new Date().toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
const timeOf = (text) => new Date(text).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", hourCycle: "h23" });

function signedInMessage(again) {
  message = { kind: "success", text: `${again ? "Signed in again" : "Signed in"} at ${clock()} as ` +
    `${roleOf(view.state.principal)} in the account ${view.state.account}.` };
}

async function signIn() {
  const way = form.way;
  const again = view.signed_in && view.state.sign_in === way && (way !== WAYS.profile || view.state.profile === form.profile);
  const body = { way, profile: way === WAYS.profile ? form.profile : "", region: form.region.trim() };
  try {
    await call("POST", "/api/aws/signin", body);
    await refresh();
    form.found = null;
    form.reach = {};
    signedInMessage(again);
    if (afterSignIn) openChosen(afterSignIn);
    else draw();
  } catch (error) {
    if (error.status !== 409 || way !== WAYS.profile) { fail(error); return; }
    try {
      await call("POST", "/api/aws/login", body);
      await refresh();
      draw();
      watchJob(signIn);
    } catch (loginError) { fail(loginError); }
  }
}

// startPortal starts a sign-in on the access portal: the wizard opens its page with the code
// in the browser, and the page polls until the person approves it.
async function startPortal(startURL, region) {
  message = null;
  form.accounts = null;
  form.roles = null;
  try {
    await call("POST", "/api/aws/portal", { start_url: startURL.trim(), region: region.trim() });
    await refresh();
    draw();
    watchPortal();
  } catch (error) { fail(error); }
}

let portalTimer = null;

// watchPortal polls the state until the sign-in on the portal is approved or fails. During
// Create or Remove the watch of the job polls already.
function watchPortal() {
  window.clearInterval(portalTimer);
  portalTimer = window.setInterval(async () => {
    try {
      await refresh();
    } catch (error) {
      window.clearInterval(portalTimer);
      fail(error);
      return;
    }
    if (view.portal?.status === "waiting") return;
    window.clearInterval(portalTimer);
    if (view.portal?.status === "approved") await portalApproved();
    draw();
  }, 1500);
}

// portalApproved lists the accounts of the new sign-in. When a job waits for it, the wizard
// goes on with the account and the role of the job, which the person cannot change there.
async function portalApproved() {
  if (view.job?.sign_in === WAYS.portal) {
    await chooseRole(view.state.account, view.state.role, false);
    return;
  }
  try {
    form.accounts = (await call("GET", "/api/aws/portal/accounts")).accounts;
    form.account = form.accounts.some((account) => account.id === view.state.account) ? view.state.account
      : form.accounts[0]?.id ?? "";
    await loadRoles();
  } catch (error) { fail(error); }
}

async function loadRoles() {
  form.roles = null;
  if (form.account === "") { form.roles = []; draw(); return; }
  try {
    form.roles = (await call("GET", `/api/aws/portal/roles?account=${encodeURIComponent(form.account)}`)).roles;
    form.role = form.roles.includes(view.state.role) ? view.state.role : form.roles[0] ?? "";
  } catch (error) { form.roles = []; fail(error); return; }
  draw();
}

async function chooseRole(account, role, cache) {
  try {
    await call("POST", "/api/aws/portal/role", { account, role, region: form.region?.trim() ?? view.state.region, cache });
    const resumed = view.job?.sign_in === WAYS.portal;
    await refresh();
    if (!resumed) {
      form.found = null;
      form.reach = {};
      form.accounts = null;
      signedInMessage(false);
      if (afterSignIn) { openChosen(afterSignIn); return; }
    }
    draw();
  } catch (error) { fail(error); }
}

// portalCode shows the code of a sign-in that waits, and the page of the portal that
// approves it. The wizard opened the page; the link opens it again.
function portalCode(portal) {
  return el("div", { class: "block" },
    el("p", {}, "Your browser shows the access portal of your organization. Check that the page shows this code, " +
      "then approve the sign-in:"),
    el("p", { class: "code", "aria-label": "Code" }, portal.user_code),
    el("p", {}, el("span", { class: "spinner" }), `Waiting for the approval. The code ends at ${timeOf(portal.expires)}. `,
      el("a", { href: portal.verify, target: "_blank", rel: "noopener" }, "Open the page again")));
}

function portalChoice() {
  const accounts = form.accounts;
  if (!accounts) return el("p", {}, el("span", { class: "spinner" }), "Reading your accounts…");
  if (accounts.length === 0) return el("div", { class: "notice notice-warning" }, "This sign-in has no account.");
  return el("div", { class: "block" },
    el("label", { class: "field" }, "Account",
      el("select", { onchange: (event) => { form.account = event.target.value; loadRoles(); } },
        accounts.map((account) => el("option", { value: account.id, selected: account.id === form.account },
          `${account.name} (${account.id})`)))),
    form.roles === null ? el("p", {}, el("span", { class: "spinner" }), "Reading the roles…")
      : el("label", { class: "field" }, "Role",
        el("select", { onchange: (event) => { form.role = event.target.value; } },
          form.roles.map((role) => el("option", { value: role, selected: role === form.role }, role)))),
    el("label", { class: "check" },
      el("input", { type: "checkbox", checked: form.cache, onchange: (event) => { form.cache = event.target.checked; } }),
      " Also keep this sign-in for the AWS command line and other tools on this machine. The wizard then writes " +
        "its token into ~/.aws/sso/cache. Without it, the sign-in stays in the memory of the wizard."));
}

// portalButton is the button that starts a sign-in on the portal. Typing changes only the
// button, so that the field keeps the focus.
let portalButton = null;
const portalReady = () => !jobRunning() && view.portal?.status !== "waiting" && form.startURL.trim() !== "" &&
  form.portalRegion.trim() !== "";
const followPortalFields = () => { if (portalButton) portalButton.disabled = !portalReady(); };

function portalBlock() {
  const portal = view.portal;
  const waiting = portal?.status === "waiting";
  const known = form.portals.map((one) => el("option", { value: one.start_url }));
  return [
    el("label", { class: "field" }, "Start URL of the access portal",
      el("input", { type: "url", value: form.startURL, list: "portals", autocomplete: "off", spellcheck: "false",
        placeholder: "https://example.awsapps.com/start", disabled: waiting, oninput: (event) => {
          form.startURL = event.target.value;
          const found = form.portals.find((one) => one.start_url === form.startURL);
          if (found) {
            form.portalRegion = found.region;
            event.target.closest("main").querySelector("#portal-region").value = found.region;
          }
          followPortalFields();
        } }),
      el("datalist", { id: "portals" }, known),
      el("span", { class: "help" }, form.portals.length > 0
        ? "The portal of your organization. The wizard found it in ~/.aws/config."
        : "The address where you sign in to AWS at your organization, such as https://example.awsapps.com/start.")),
    el("label", { class: "field" }, "Region of IAM Identity Center",
      el("input", { id: "portal-region", type: "text", value: form.portalRegion, autocomplete: "off",
        spellcheck: "false", placeholder: "us-east-1", disabled: waiting, oninput: (event) => {
          form.portalRegion = event.target.value;
          followPortalFields();
        } })),
    waiting ? portalCode(portal) : null,
    portal?.status === "failed" ? el("div", { class: "notice notice-error", role: "alert" }, portal.error) : null,
    portal?.status === "approved" && form.accounts !== undefined ? portalChoice() : null,
  ];
}

function wayChoice(value, title, text) {
  const selected = form.way === value;
  return el("label", { class: `choice${selected ? " is-selected" : ""}` },
    el("input", { type: "radio", name: "way", value, checked: selected,
      onchange: () => { form.way = value; message = null; draw(); } }),
    el("span", { class: "choice-title" }, title),
    el("span", { class: "choice-text" }, text));
}

function profileBlock() {
  return [
    form.profiles.length === 0 ? el("div", { class: "notice notice-warning" },
      "This machine has no AWS profile in ~/.aws/config or ~/.aws/credentials. Sign in with IAM Identity Center " +
        "instead.") : null,
    el("label", { class: "field" }, "Profile",
      el("select", { onchange: (event) => { form.profile = event.target.value; draw(); } },
        form.profiles.map((name) => el("option", { value: name, selected: name === form.profile }, name)))),
  ];
}

function signInButton() {
  const approved = view.portal?.status === "approved";
  if (form.way !== WAYS.portal) {
    const again = view.signed_in && view.state.sign_in === form.way;
    return button(again ? "Sign in again" : "Sign in", again ? "secondary" : "primary", signIn,
      jobRunning() || (form.way === WAYS.profile && form.profile === ""));
  }
  if (approved && form.accounts) {
    return button("Use this role", "primary", () => chooseRole(form.account, form.role, form.cache),
      jobRunning() || !form.role);
  }
  portalButton = button(view.signed_in && view.state.sign_in === WAYS.portal ? "Sign in again" : "Sign in on the portal",
    "primary", () => startPortal(form.startURL, form.portalRegion), !portalReady());
  return portalButton;
}

function drawSignIn() {
  if (form.profiles === null) {
    loadProfiles();
    return [el("h1", {}, "Sign in to AWS"), el("p", {}, el("span", { class: "spinner" }), "Reading your profiles…")];
  }
  const state = view.state;
  if (form.region === null) form.region = view.default_region ?? "";
  const signedIn = view.signed_in;
  return [
    el("h1", {}, "Sign in to your AWS account."),
    el("p", { class: "lead" }, "The wizard works as you, with your permissions, and only while it runs. The next " +
      "step reads your account and changes nothing."),
    el("div", { class: "choices choices-list", role: "radiogroup", "aria-label": "Way to sign in" },
      wayChoice(WAYS.portal, "IAM Identity Center", "Sign in on the access portal of your organization in the " +
        "browser. The wizard needs no AWS command line and keeps the sign-in in memory."),
      wayChoice(WAYS.profile, "A profile on this machine", "A profile of the AWS command line or of another tool, " +
        "such as Granted, that is signed in already."),
      form.environment ? wayChoice(WAYS.environment, "The keys of the environment", "The AWS keys that the " +
        "wizard got when it started, for example from assume of Granted. They cannot be renewed here.") : null),
    form.way === WAYS.portal ? portalBlock() : null,
    form.way === WAYS.profile ? profileBlock() : null,
    el("label", { class: "field" }, "Region",
      el("input", { type: "text", value: form.region, autocomplete: "off", spellcheck: "false",
        placeholder: "the region that is used most", oninput: (event) => { form.region = event.target.value; } }),
      el("span", { class: "help" }, "The region of the control plane, such as us-west-2. The next step surveys it " +
        "and can change it. Empty: the region where your account runs the most.")),
    signedIn ? el("dl", { class: "facts" },
      el("div", {}, el("dt", {}, "Account"), el("dd", {}, state.account)),
      el("div", {}, el("dt", {}, "Signed in as"), el("dd", {}, roleOf(state.principal))),
      el("div", {}, el("dt", {}, "Region"), el("dd", {}, state.region || "the region that is used most"))) : null,
    view.job?.name === "login" ? jobBlock() : null,
    afterSignIn ? el("p", { class: "help" }, AFTER_SIGN_IN[afterSignIn]) : null,
    notice(),
    buttons(
      button("Back", "secondary", signInBack),
      signInButton(),
      button("Continue", "primary", () => (afterSignIn ? openChosen(afterSignIn) : go("where")),
        !signedIn || jobRunning())),
  ];
}

// afterSignIn is the page that the person chose on the page of the control plane, Change or upgrade… or Remove…,
// while the sign-in step asks for the sign-in that the page needs. "" is the steps of a first installation.
let afterSignIn = "";
const AFTER_SIGN_IN = { review: "After the sign-in, the wizard goes on to the review of the change.",
  remove: "After the sign-in, the wizard goes on to the removal." };

// openWithSignIn opens the review of a new run, or the removal, from the page of the control plane. Both call
// AWS: without a sign-in, the person signs in first, and the wizard then goes on to the chosen page.
function openWithSignIn(next) {
  if (view.signed_in) {
    openChosen(next);
    return;
  }
  afterSignIn = next;
  go("signin");
}

// openChosen opens the page that the person chose on the page of the control plane. The review is a new one: the
// last review can be of another run, such as the first installation.
function openChosen(next) {
  afterSignIn = "";
  if (next === "review") reviewAgain();
  else go(next);
}

function signInBack() {
  const back = afterSignIn ? "done" : "checks";
  afterSignIn = "";
  go(back);
}

// signInAgainBlock asks for a new sign-in while a step of Create or Remove waits for it. The
// step goes on by itself after the sign-in, with the same account and role.
function signInAgainBlock() {
  const job = view.job;
  if (job?.status !== "running" || !job.sign_in) return null;
  if (job.sign_in === WAYS.profile) {
    return el("div", { class: "notice notice-warning", role: "alert" },
      el("strong", {}, "The AWS sign-in ended. The step waits. "),
      `Sign in again to the profile ${view.state.profile}: with Sign in for a profile of IAM Identity Center, or ` +
        "with the tool that gives the profile its credentials, such as Granted. Then press Continue.",
      buttons(button("Sign in", "secondary", loginProfileAgain), button("Continue", "primary", resumeProfile)));
  }
  const portal = view.portal;
  const waiting = portal?.status === "waiting";
  return el("div", { class: "notice notice-warning", role: "alert" },
    el("strong", {}, "The AWS sign-in ended. The step waits. "),
    `Sign in again on ${view.state.portal?.start_url ?? "the access portal"} with the role ${view.state.role} in the ` +
      `account ${view.state.account}. The step goes on after the sign-in.`,
    waiting ? portalCode(portal) : null,
    portal?.status === "failed" ? el("p", { class: "bad" }, portal.error) : null,
    waiting ? null : buttons(button("Sign in again", "primary", async () => {
      await startPortal(view.state.portal.start_url, view.state.portal.region);
    })));
}

// loginProfileAgain signs the profile in on its access portal while the step waits. The code to approve shows in
// the log of the step.
async function loginProfileAgain() {
  try {
    await call("POST", "/api/aws/login", { profile: view.state.profile, region: view.state.region ?? "" });
    await refresh();
    draw();
  } catch (error) { fail(error); }
}

async function resumeProfile() {
  try {
    await call("POST", "/api/aws/resume", {});
    await refresh();
    draw();
  } catch (error) { fail(error); }
}

// ---------------------------------------------------------------- 4. sign in to Google Cloud

// startGcpSignIn starts a sign-in with Google: the wizard opens the page of Google in the browser, and this page polls
// until the browser comes back to the wizard.
async function startGcpSignIn() {
  message = null;
  try {
    await call("POST", "/api/gcp/signin");
    await refresh();
    draw();
    watchGcp();
  } catch (error) { fail(error); }
}

let gcpTimer = null;

// watchGcp polls the state until the sign-in with Google ends, and goes on to the projects when it worked.
function watchGcp() {
  window.clearInterval(gcpTimer);
  gcpTimer = window.setInterval(async () => {
    try {
      await refresh();
    } catch (error) {
      window.clearInterval(gcpTimer);
      fail(error);
      return;
    }
    if (view.gcp?.status === "waiting") return;
    window.clearInterval(gcpTimer);
    if (view.gcp?.status === "approved" && step === "gcp-signin") {
      openProjects();
      return;
    }
    draw();
  }, 1500);
}

function openProjects() {
  form.gcpProjects = null;
  go("project");
}

function drawGcpSignIn() {
  const gcp = view.gcp ?? {};
  const waiting = gcp.status === "waiting";
  const signedIn = Boolean(gcp.email) && !waiting;
  return [
    el("h1", {}, "Sign in to Google Cloud"),
    el("p", { class: "lead" }, "The wizard opens the sign-in page of Google in your browser. S.R.C. asks for your " +
      "email address and for access to Google Cloud as you. It keeps the sign-in in " + gcp.where +
      ", never in the files of the setup. To end it, run ", el("code", {}, "clanker gcp logout"), "."),
    signedIn ? el("div", { class: "notice notice-success" }, `Signed in to Google Cloud as ${gcp.email}.`) : null,
    waiting ? el("p", {}, el("span", { class: "spinner" }), "Waiting for you to sign in in your browser. ",
      el("a", { href: gcp.url, target: "_blank", rel: "noopener" }, "Open the sign-in page of Google"),
      " if no page opened.") : null,
    gcp.status === "failed" ? el("div", { class: "notice notice-error", role: "alert" }, gcp.error) : null,
    notice(),
    buttons(
      button("Back", "secondary", () => go("checks")),
      button(signedIn ? "Sign in with another account" : "Sign in with Google", signedIn ? "secondary" : "primary",
        startGcpSignIn, waiting || jobRunning()),
      signedIn ? button("Continue", "primary", openProjects) : null),
  ];
}

// ---------------------------------------------------------------- 4b. Google Cloud project

async function loadGcpProjects() {
  form.gcpProjectsError = "";
  try {
    form.gcpProjects = (await call("GET", "/api/gcp/projects")).projects;
  } catch (error) {
    form.gcpProjects = [];
    if (error.status === 409) {
      go("gcp-signin");
      message = { kind: "error", text: error.message };
      draw();
      return;
    }
    form.gcpProjectsError = error.message;
    draw();
    return;
  }
  const saved = view.state.gcp_project;
  form.gcpProject = form.gcpProjects.some((project) => project.id === saved) ? saved : "";
  draw();
}

function projectField() {
  return el("label", { class: "field" }, "Project",
    el("select", { onchange: (event) => { form.gcpProject = event.target.value; draw(); } },
      el("option", { value: "", selected: form.gcpProject === "" }, "Choose a project"),
      form.gcpProjects.map((project) => el("option", { value: project.id, selected: project.id === form.gcpProject },
        project.name ? `${project.name} (${project.id})` : project.id))));
}

async function saveGcpProject() {
  try {
    await call("POST", "/api/gcp/project", { project: form.gcpProject });
    await refresh();
    message = { kind: "success", text: `The project ${form.gcpProject} is chosen.` };
    draw();
  } catch (error) { fail(error); }
}

function drawProject() {
  if (form.gcpProjects === null) {
    loadGcpProjects();
    return [el("h1", {}, "Choose the project"), el("p", {}, el("span", { class: "spinner" }),
      "Listing the projects that you can see…")];
  }
  if (form.gcpProjectsError) {
    return [
      el("h1", {}, "Choose the project"),
      el("div", { class: "notice notice-error", role: "alert" }, "Google Cloud did not list your projects: " +
        form.gcpProjectsError),
      buttons(button("Back", "secondary", () => go("gcp-signin")), button("Try again", "primary", openProjects)),
    ];
  }
  const chosen = view.state.gcp_project;
  return [
    el("h1", {}, "Choose the project"),
    el("p", { class: "lead" }, "Signed in to Google Cloud as ", el("strong", {}, view.gcp?.email ?? ""),
      ". These are the active projects that you can see. The control plane goes into the project that you choose."),
    form.gcpProjects.length === 0
      ? el("div", { class: "notice notice-warning" }, "You can see no active project with this sign-in. Ask for " +
        "access to a project, or sign in with another account.")
      : projectField(),
    notice(),
    buttons(
      button("Back", "secondary", () => go("gcp-signin")),
      button("Choose this project", chosen ? "secondary" : "primary", saveGcpProject,
        !form.gcpProject || form.gcpProject === chosen),
      chosen ? button("Continue", "primary", () => { form.gcpReport = null; go("survey"); }) : null),
  ];
}

// ---------------------------------------------------------------- 4c. survey of the Google Cloud project

async function runGcpSurvey() {
  form.gcpSurveying = true;
  message = null;
  draw();
  try {
    form.gcpReport = await call("POST", "/api/gcp/survey", { region: form.gcpRegion.trim(),
      check_model: form.gcpCheckModel });
    await refresh();
  } catch (error) {
    form.gcpSurveying = false;
    if (error.status === 409) {
      go("gcp-signin");
      message = { kind: "error", text: error.message };
      draw();
      return;
    }
    fail(error);
    return;
  }
  form.gcpSurveying = false;
  draw();
}

const notChecked = (error) => (error ? el("p", { class: "bad" }, error) : null);

function apisSection(apis) {
  return [
    el("h2", {}, "APIs"),
    notChecked(apis.error),
    apis.error ? null : apis.missing.length === 0
      ? el("p", { class: "ok" }, `All ${apis.needed.length} APIs that the home stack needs are enabled.`)
      : el("p", {}, `Not enabled (${apis.missing.length} of ${apis.needed.length}): `,
        ...apis.missing.map((api, index) => [index > 0 ? ", " : "", el("code", {}, api)])),
  ];
}

function permissionsSection(permissions) {
  const missing = permissions.list.filter((permission) => permission.has !== "yes");
  return [
    el("h2", {}, "Your permissions"),
    notChecked(permissions.error),
    permissions.error ? null : missing.length === 0
      ? el("p", { class: "ok" }, `You have all ${permissions.list.length} permissions that the home stack needs.`)
      : el("table", {},
        el("thead", {}, el("tr", {}, el("th", {}, "Area"), el("th", {}, "Permission"), el("th", {}, "You have it"))),
        el("tbody", {}, missing.map((permission) => el("tr", {}, el("td", {}, permission.area),
          el("td", {}, el("code", {}, permission.name)),
          permission.has === "no" ? el("td", { class: "bad" }, "no") : el("td", {}, `unknown: ${permission.why}`))))),
  ];
}

function denySection(guard) {
  return [
    el("h2", {}, "Deny guard"),
    el("p", {}, "Can you create IAM deny policies (", el("code", {}, "iam.denypolicies.create"), ")? The guard " +
      "keeps the agent identities from changing IAM."),
    el("ul", {},
      el("li", {}, `On the project: ${guard.on_project}`),
      guard.organization ? el("li", {}, `On the organization ${guard.organization}: ${guard.on_organization}`)
        : guard.on_organization ? el("li", {}, `On the organization: ${guard.on_organization}`)
          : el("li", {}, "The project has no organization.")),
    notChecked(guard.error),
  ];
}

function policiesSection(policies) {
  return [
    el("h2", {}, "Organization policies"),
    notChecked(policies.error),
    policies.error ? null : el("table", {},
      el("thead", {}, el("tr", {}, el("th", {}, "Constraint"), el("th", {}, "Effective policy"),
        el("th", {}, "Blocks the plan"))),
      el("tbody", {}, policies.list.map((policy) => el("tr", {},
        el("td", {}, el("code", {}, policy.constraint)), el("td", {}, policy.effect),
        el("td", { class: policy.blocks === "no" ? "ok" : "bad" }, `${policy.blocks}: ${policy.why}`))))),
  ];
}

function capacitySection(region, capacity) {
  return [
    el("h2", {}, `Arm machines in ${region}`),
    capacity.zones.length === 0 ? null : el("table", {},
      el("thead", {}, el("tr", {}, el("th", {}, "Zone"), el("th", {}, "C4A"), el("th", {}, "T2A"))),
      el("tbody", {}, capacity.zones.map((zone) => el("tr", {}, el("td", {}, zone.name),
        el("td", { class: zone.c4a ? "ok" : "bad" }, zone.c4a ? "yes" : "no"),
        el("td", { class: zone.t2a ? "ok" : "bad" }, zone.t2a ? "yes" : "no"))))),
    capacity.quotas.length === 0 ? null : el("p", {}, "Quotas of the region: ", capacity.quotas
      .map((quota) => `${quota.metric} ${quota.usage} used of ${quota.limit}`).join(", "), "."),
    notChecked(capacity.error),
  ];
}

function modelSection(model) {
  return [
    el("h2", {}, "Gemini on Vertex AI"),
    el("p", { class: "help" }, "The control plane on Google Cloud calls Gemini on Vertex AI with the service " +
      "account of its instance. It uses gemini-3.1-pro-preview as the Author, the Investigator, the Reviewer and the Explainer, " +
      "and gemini-3.5-flash-lite for the triage. Google bills each token to the project."),
    el("p", { class: model.answers === "yes" ? "ok" : model.answers === "no" ? "bad" : "" },
      model.answers ? `${model.model} answers: ${model.answers}. ${model.detail}` : `${model.model}: ${model.detail}`),
  ];
}

function reportBlock(report) {
  return [
    el("p", { class: "lead" }, `The survey of ${report.project} in ${report.region} only read the project. ` +
      "It changed nothing and enabled nothing."),
    ...apisSection(report.apis), ...permissionsSection(report.permissions), ...denySection(report.deny_guard),
    ...policiesSection(report.policies), ...capacitySection(report.region, report.capacity),
    ...modelSection(report.model),
  ];
}

function drawSurvey() {
  form.gcpRegion = form.gcpRegion || view.state.gcp_region || "us-central1";
  return [
    el("h1", {}, "Survey the project"),
    el("p", { class: "lead" }, "The wizard reads ", el("code", {}, view.state.gcp_project ?? ""), " with your " +
      "sign-in: your permissions, the organization policies, the enabled APIs and the Arm machines of the region. " +
      "It changes nothing in the project."),
    el("label", { class: "field" }, "Region",
      el("input", { type: "text", value: form.gcpRegion, autocomplete: "off", spellcheck: "false",
        oninput: (event) => { form.gcpRegion = event.target.value; } })),
    el("label", { class: "check" },
      el("input", { type: "checkbox", checked: form.gcpCheckModel,
        onchange: (event) => { form.gcpCheckModel = event.target.checked; } }),
      " Also call Gemini on Vertex AI once, with a short answer. It costs a fraction of a cent."),
    form.gcpSurveying ? el("p", {}, el("span", { class: "spinner" }), "Reading the project…") : null,
    notice(),
    form.gcpReport ? reportBlock(form.gcpReport) : null,
    buttons(
      button("Back", "secondary", () => go("project")),
      button(form.gcpReport ? "Survey again" : "Survey the project", form.gcpReport ? "secondary" : "primary",
        runGcpSurvey, form.gcpSurveying),
      form.gcpReport ? button("Continue", "primary", () => go("gcp-place"), form.gcpSurveying) : null),
  ];
}

// ---------------------------------------------------------------- 4d. Google Cloud network

// gcpPlaceForm fills the form of the step Network of Google Cloud from the saved choice.
function gcpPlaceForm() {
  const saved = view.state.gcp_place ?? {};
  form.gcpPlace = { network: saved.network ?? "", subnet: saved.subnet ?? "", dns_domain: saved.dns_domain ?? "",
    proxy_subnet_range: saved.proxy_subnet_range ?? "", access: saved.access ?? "network",
    without_deny_guard: saved.without_deny_guard ?? false, database_tier: saved.database_tier ?? "db-g1-small" };
}

function gcpField(label, key, help) {
  return el("label", { class: "field" }, label,
    el("input", { type: "text", value: form.gcpPlace[key], autocomplete: "off", spellcheck: "false",
      oninput: (event) => { form.gcpPlace[key] = event.target.value; } }),
    help ? el("span", { class: "help" }, help) : null);
}

function gcpAccessChoice(value, title, text) {
  return el("label", { class: "choice" },
    el("input", { type: "radio", name: "gcp-access", value, checked: form.gcpPlace.access === value,
      onchange: () => { form.gcpPlace.access = value; } }),
    el("span", {}, el("strong", {}, title), el("span", { class: "help" }, text)));
}

// denyGuardAllowed says whether the survey found that the person can create the IAM deny policy of the guard.
function denyGuardAllowed() {
  const guard = form.gcpReport?.deny_guard;
  return guard?.on_project === "yes" || guard?.on_organization === "yes";
}

function drawGcpPlace() {
  if (form.gcpPlace === null) gcpPlaceForm();
  const region = view.state.gcp_region ?? "";
  return [
    el("h1", {}, "Choose the network"),
    el("p", { class: "lead" }, `The control plane uses a network and a subnet of yours in ${region}, with Private ` +
      "Google Access. The installer adds a proxy-only subnet when the network has none in the region, Cloud NAT " +
      "when no NAT covers the subnet, firewall rules that admit IAP and the load balancer to the core and the load " +
      "balancer to Keycloak, and egress rules that let the runners reach only the load balancer and the Google " +
      "APIs. Nothing gets an external address."),
    gcpField("Network", "network", "projects/PROJECT/global/networks/NAME"),
    gcpField("Subnet", "subnet", `projects/PROJECT/regions/${region}/subnetworks/NAME`),
    gcpField("Range of the proxy-only subnet", "proxy_subnet_range", "Only when the network has no proxy-only " +
      "subnet in the region: a free range of 64 addresses or more, such as 10.129.0.0/23."),
    gcpField("Delegated domain of the names", "dns_domain", "Such as gcp.example.com. The installer makes a " +
      "Cloud DNS zone for it and shows the 4 NS records to add in its parent zone."),
    el("fieldset", { class: "choices" }, el("legend", {}, "How people reach the dashboard"),
      gcpAccessChoice("network", "Through the network", "This machine and the browsers of the people have a " +
        "path into the network, such as a VPN."),
      gcpAccessChoice("tunnel", "Through the tunnel of the desktop app", "No path into the network: the app opens " +
        "an IAP tunnel to the core and shows the dashboard in its own window.")),
    denyGuardAllowed() ? null : el("label", { class: "check" },
      el("input", { type: "checkbox", checked: form.gcpPlace.without_deny_guard,
        onchange: (event) => { form.gcpPlace.without_deny_guard = event.target.checked; } }),
      " Run without the IAM deny policy of the guard. The survey found that you cannot create it: it needs " +
        "roles/iam.denyAdmin on the organization. Without it only their allow bindings limit the agent " +
        "identities. The installer records this choice."),
    notice(),
    buttons(
      button("Back", "secondary", () => go("survey")),
      button("Continue", "primary", saveGcpPlace)),
  ];
}

async function saveGcpPlace() {
  try {
    await call("POST", "/api/gcp/place", form.gcpPlace);
    await refresh();
    go("review");
  } catch (error) { fail(error); }
}

function drawGcpReview() {
  const reviewed = (view.review ?? []).length > 0;
  if (!reviewed && !message) startReview();
  return [
    el("h1", {}, reviewed ? "This is what the wizard will create in Google Cloud." : "Working out what will be created"),
    el("p", { class: "lead" }, `Phase 1 of the control plane ${view.state.env} in the project ` +
      `${view.state.gcp_project}. The installer checks the network against the project before it plans, and ` +
      "applies only a plan that changes nothing of other owners. It costs about 30 USD each week."),
    reviewed ? reviewTable(view.review) : null,
    notice(),
    buttons(
      button("Back", "secondary", () => go("gcp-place")),
      button("Create", "primary", startDeploy, !reviewed || jobRunning())),
  ];
}

function drawGcpCreate() {
  const failed = view.job?.status === "failed";
  return [
    el("h1", {}, failed ? "The installation stopped." : "Creating S.R.C. in your Google Cloud project"),
    el("p", { class: "lead" }, failed
      ? "Fix the cause that the log names, then press Create again. It goes on from the step that failed."
      : "This takes a while: the database and the certificate take the longest. When the log shows the 4 NS " +
        "records, add them in the parent zone of the domain; the installer waits for them. Then it copies the " +
        "runner image, makes the image of the core, applies layer 00-bootstrap, starts the core with a Cloud " +
        "Run job for each runner and shows its serial port."),
    jobSteps(view.job),
    plansBlock(view.job),
    jobBlock(),
    notice(),
    failed ? buttons(button("Back to the review", "secondary", reviewAgain),
      button("Create again", "primary", startDeploy, jobRunning())) : null,
  ];
}

function drawGcpDone() {
  const result = view.state.gcp_result;
  if (!result) {
    return [el("h1", {}, "S.R.C. is not installed in your Google Cloud project."),
      buttons(button("Back to the review", "secondary", () => go("review")))];
  }
  return [
    el("h1", {}, "Your control plane runs in Google Cloud."),
    el("p", { class: "lead" }, "The dashboard and Keycloak answer behind the internal load balancer with its " +
      "certificate. The installer applied layer 00-bootstrap and wrote its outputs as the setting " +
      "CLANKER_GCP_BOOTSTRAP. The core plans the layers above it and starts its runners on Cloud Run."),
    el("dl", { class: "facts" },
      el("div", {}, el("dt", {}, "Dashboard"), el("dd", {}, result.dashboard_url)),
      el("div", {}, el("dt", {}, "Keycloak"), el("dd", {}, result.keycloak_url)),
      el("div", {}, el("dt", {}, `NS records of ${result.dns_domain}`),
        el("dd", {}, (result.name_servers ?? []).join(", "))),
      el("div", {}, el("dt", {}, "Price of one week, about"), el("dd", {}, `${money(result.weekly_usd)} USD`))),
    ...gcpOpening(result),
    notice(),
    el("h2", {}, "Remove"),
    el("p", { class: "help" }, "Remove stops the core and its runners, destroys the layers of the environment " +
      "and everything that Create made, and checks that nothing is left. It refuses while layer 20-cluster or a " +
      "layer above it has resources. Cloud " +
      `SQL keeps a final backup of the database for 30 days unless you choose none. Type ${view.state.env} to ` +
      "confirm. Then delete the NS records in the parent zone."),
    el("label", { class: "check" },
      el("input", { type: "checkbox", checked: form.gcpFinalBackup,
        onchange: (event) => { form.gcpFinalBackup = event.target.checked; } }),
      " Keep a final backup of the database"),
    el("label", { class: "field" }, "Name of the environment",
      el("input", { type: "text", value: form.gcpConfirm, autocomplete: "off", spellcheck: "false",
        oninput: (event) => { form.gcpConfirm = event.target.value; } })),
    buttons(button(`Remove ${view.state.env}`, "danger", startGcpRemove, jobRunning())),
  ];
}

// gcpOpening says how to open the dashboard: through the network, or through the tunnel window of the app, with
// the values that the window asks for.
function gcpOpening(result) {
  if (result.access !== "tunnel") {
    return [el("p", { class: "help" }, `Open ${result.dashboard_url} from a machine with a path into the network.`)];
  }
  const host = (url) => { try { return new URL(url).hostname; } catch { return url; } };
  return [
    el("h2", {}, "Open the dashboard through the tunnel"),
    el("p", { class: "help" }, "In the menu of the app, choose Open Dashboard Through Tunnel… and give these " +
      "values. The window opens the dashboard through an IAP tunnel to the core. You need the role IAP-secured " +
      "Tunnel User (roles/iap.tunnelResourceAccessor) on the project, for port 8443."),
    el("dl", { class: "facts" },
      el("div", {}, el("dt", {}, "Project"), el("dd", {}, result.project)),
      el("div", {}, el("dt", {}, "Zone"), el("dd", {}, result.zone)),
      el("div", {}, el("dt", {}, "Instance group of the core"), el("dd", {}, result.group)),
      el("div", {}, el("dt", {}, "Dashboard"), el("dd", {}, host(result.dashboard_url))),
      el("div", {}, el("dt", {}, "Keycloak"), el("dd", {}, host(result.keycloak_url)))),
  ];
}

async function startGcpRemove() {
  try {
    await call("POST", "/api/gcp/remove", { env: form.gcpConfirm, final_backup: form.gcpFinalBackup });
    form.gcpConfirm = "";
    await refresh();
    go("remove");
    watchJob();
  } catch (error) { fail(error); }
}

// ---------------------------------------------------------------- 5. network

const NEW_NETWORK = "new";

// usedNetwork returns the network of a survey where the home stack of the environment exists, or null. A wizard that
// starts again chooses it, not the network that the survey proposes.
function usedNetwork(found) {
  const used = view.used_place;
  if (!used || used.region !== found.region) return null;
  return found.networks.some((network) => network.id === used.network) ? used.network : null;
}

// movesEnvironment says that the choice is not the network where the home stack of the environment exists.
const movesEnvironment = (found) => Boolean(view.used_place) &&
  (form.place !== view.used_place.network || found.region !== view.used_place.region);

// usedBlock says where the home stack of the environment exists. The wizard keeps that network: another one would
// replace the core, the database and the load balancer. Remove… leads to the removal, which then leads back here.
function usedBlock(found) {
  const used = view.used_place;
  if (!used) return null;
  const moves = movesEnvironment(found);
  return el("div", { class: `notice notice-${moves ? "warning" : "success"}`, role: "status" },
    el("strong", {}, `The home stack of ${view.state.env} is in the network ${used.network} of ${used.region}. `),
    moves ? "Another network would replace the core, the database and the load balancer, so the wizard keeps this " +
      "one. To move the environment, remove it first, then create it again."
      : `${runLabel()} keeps it, with its subnets ${used.subnets.join(", ")}.`,
    moves ? buttons(button("Remove…", "secondary", () => { removeBack = "where"; go("remove"); })) : null);
}

async function survey(region) {
  form.surveying = true;
  message = null;
  draw();
  try {
    form.found = await call("POST", "/api/aws/discover", { region });
    form.reach = {};
    const proposal = form.found.placement;
    form.place = usedNetwork(form.found) ?? (proposal.mode === "existing" ? proposal.network_id : NEW_NETWORK);
  } catch (error) {
    form.found = form.found ?? { failed: true };
    message = { kind: "error", text: error.message };
  }
  form.surveying = false;
  draw();
}

// probe tests the path from this machine to a network: a short connection to port 443 of
// an address that exists in it. The result is a fact for the person, never a block.
async function probe(network) {
  form.reach[network] = { status: "testing" };
  draw();
  try {
    form.reach[network] = await call("POST", "/api/aws/probe", { network });
  } catch (error) {
    form.reach[network] = { status: "nothing", text: `the test did not run: ${error.message}` };
  }
  draw();
}

function choosePlace(place) {
  form.place = place;
  if (place !== NEW_NETWORK && !form.reach[place]) probe(place);
  draw();
}

async function savePlace() {
  const body = form.place === NEW_NETWORK ? { mode: "new" }
    : { mode: "existing", network: form.place, access_cidrs: form.access ?? [] };
  try {
    await call("POST", "/api/aws/place", body);
    await refresh();
    form.details = null;
    form.bedrock = null;
    form.model = "";
    go("key");
  } catch (error) { fail(error); }
}

const PRIVATE_OUTBOUND = new Set(["nat", "routed", "unknown"]);

function zonesOf(network) {
  return new Set(network.subnets.filter((subnet) => PRIVATE_OUTBOUND.has(subnet.outbound))
    .map((subnet) => subnet.zone)).size;
}

// outboundOf says where the default routes of the private subnets go.
function outboundOf(network) {
  const kinds = new Set(network.subnets.filter((subnet) => PRIVATE_OUTBOUND.has(subnet.outbound))
    .map((subnet) => subnet.outbound));
  if (kinds.size === 1 && kinds.has("unknown")) {
    return "This account cannot see its route tables, so the wizard cannot see their outbound route";
  }
  const parts = [];
  if (kinds.has("nat")) parts.push("a NAT gateway");
  if (kinds.has("routed")) parts.push("an equivalent, such as a transit gateway");
  if (kinds.has("unknown")) parts.push("a route that this account cannot see");
  return parts.length === 0 ? "No private subnet has outbound access" : `Their default route goes to ${parts.join(" or ")}`;
}

// routerOf names the router that the survey found. It is a hint, never a requirement.
function routerOf(network) {
  if (!network.router) return "The survey found no router in it; a path that this account cannot see can reach it";
  return network.router.covers
    ? `The survey found the Tailscale subnet router ${network.router.service}, which the load balancer admits`
    : `The survey found the Tailscale subnet router ${network.router.service}, which serves a part of it`;
}

function networkChoice(network, found) {
  const rejected = (found.placement.rejected ?? []).find((item) => item.network_id === network.id);
  const proposed = found.placement.network_id === network.id;
  const selected = form.place === network.id;
  const used = view.used_place?.network === network.id && view.used_place.region === found.region;
  const tag = used ? "used by this environment" : rejected ? "does not fit" : proposed ? "proposed" : null;
  const tags = Object.entries(network.tags ?? {}).filter(([key]) => key !== "Name" && !key.startsWith("aws:"))
    .map(([key, value]) => `${key}: ${value}`).join(", ");
  const facts = `${(network.cidrs ?? [network.cidr]).join(", ")}.` +
    (network.shared ? " Shared from another account." : "") +
    ` ${network.instances} running instances. Private subnets with outbound access in ${zonesOf(network)} ` +
    `availability zones. ${outboundOf(network)}. ${routerOf(network)}.` + (tags === "" ? "" : ` Tags: ${tags}.`);
  return el("label", { class: `choice${selected ? " is-selected" : ""}${rejected ? " is-disabled" : ""}` },
    el("input", { type: "radio", name: "network", value: network.id, checked: selected,
      disabled: Boolean(rejected), onchange: () => choosePlace(network.id) }),
    el("span", { class: "choice-title" }, network.name || network.id,
      network.shared ? el("span", { class: "tag" }, "shared from another account") : null,
      tag ? el("span", { class: "tag" }, tag) : null),
    el("span", { class: "choice-text" }, facts, rejected ? ` It does not fit because ${rejected.reason}.` : ""));
}

// reachBlock shows the test from this machine to the chosen network.
function reachBlock() {
  if (form.place === NEW_NETWORK || form.place === "") return null;
  const reach = form.reach[form.place];
  if (!reach || reach.status === "testing") {
    return el("p", {}, el("span", { class: "spinner" }), "Testing the path from this machine to the network…");
  }
  const kind = reach.status === "reachable" ? "success" : "warning";
  return el("div", { class: `notice notice-${kind}`, role: "status" },
    el("strong", {}, `Path from this machine: ${reach.text}`),
    (reach.tried ?? []).length > 0 ? el("ul", {}, reach.tried.map((line) => el("li", {}, line))) : null,
    reach.route ? el("p", { class: "help" }, `The route: ${reach.route}.`) : null,
    reach.status === "reachable" ? null : el("p", {}, "You can use the network anyway. The installer tests the path " +
      "again after it creates the load balancer, and stops before it builds anything when this machine cannot " +
      "reach it. Connect this machine to the network, or add the address range that it comes from below."),
    button("Test again", "secondary", () => probe(form.place)));
}

// accessBlock lists the address ranges outside the network that the load balancer admits.
function accessBlock() {
  if (form.place === NEW_NETWORK || form.place === "") return null;
  if (form.access === null) form.access = [...(view.state.access_cidrs ?? view.used_place?.access_cidrs ?? [])];
  const add = () => {
    const range = form.newAccess.trim();
    if (range !== "" && !form.access.includes(range)) form.access.push(range);
    form.newAccess = "";
    draw();
  };
  return [
    el("h2", {}, "Who reaches the load balancer"),
    el("p", { class: "help" }, "The load balancer is internal. It admits the address ranges of the network" +
      (form.access.length > 0 ? ` and ${form.access.join(", ")}` : "") + ". Add the range of a VPN or of another " +
      "network that people come from, when it is not one of the network."),
    ...form.access.map((range, index) => el("div", { class: "tag-row" }, el("code", {}, range),
      button(`Remove ${range}`, "secondary", () => { form.access.splice(index, 1); draw(); }))),
    el("div", { class: "tag-row" },
      el("label", { class: "field" }, "Another address range",
        el("input", { type: "text", value: form.newAccess, autocomplete: "off", spellcheck: "false",
          placeholder: "10.8.0.0/16", oninput: (event) => { form.newAccess = event.target.value; } })),
      button("Add the range", "secondary", add)),
  ];
}

function newNetworkChoice(found) {
  const free = found.new_network_cidr !== "";
  const proposed = found.placement.mode === "new";
  const selected = form.place === NEW_NETWORK;
  const tag = !free ? "no free range" : proposed ? "proposed" : null;
  return el("label", { class: `choice choice-wide${selected ? " is-selected" : ""}${free ? "" : " is-disabled"}` },
    el("input", { type: "radio", name: "network", value: NEW_NETWORK, checked: selected, disabled: !free,
      onchange: () => choosePlace(NEW_NETWORK) }),
    el("span", { class: "choice-title" }, "A new network", tag ? el("span", { class: "tag" }, tag) : null),
    el("span", { class: "choice-text" }, free
      ? `${found.new_network_cidr}, which overlaps no network of ${found.region}. It has private subnets ` +
        "and its own NAT gateway, which costs more than a network that exists. You then need a private " +
        "path to it, because the control plane has no public address."
      : `No address range between 10.64.0.0/22 and 10.255.0.0/22 is free in ${found.region}.`));
}

function rightsBlock(found) {
  if (found.rights_error) {
    return el("div", { class: "notice notice-warning" }, el("strong", {}, "Your permissions are not known."),
      `The policy simulator did not answer: ${found.rights_error}`);
  }
  const refused = (found.rights ?? []).filter((right) => !right.allowed);
  if (refused.length === 0) {
    return el("p", { class: "help" }, `Your sign-in can make the ${found.rights.length} kinds of call that the ` +
      "installation needs, by the policy simulator of IAM. A rule of your organization can still refuse one.");
  }
  return el("div", { class: "notice notice-warning" }, el("strong", {}, "Your sign-in cannot make these calls."),
    refused.map((right) => right.action).join(", "), ". The installation needs them.");
}

const holds = (region) => (region.instances > 0 || region.networks > 0
  ? `${region.instances} running instances, ${region.networks} networks` : "nothing runs here");

function regionField(found) {
  return el("label", { class: "field" }, "Region",
    el("select", { disabled: form.surveying, onchange: (event) => survey(event.target.value) },
      found.regions.map((region) => el("option", { value: region.name, selected: region.name === found.region },
        `${region.name}: ${holds(region)}`))),
    el("span", { class: "help" }, "The regions that are enabled in your account, the most used first."));
}

function drawWhere() {
  if (form.found === null) {
    if (!form.surveying) survey((view.used_place?.region ?? form.region ?? view.default_region ?? "").trim());
    return [el("h1", {}, "Looking at your AWS account"),
      el("p", {}, el("span", { class: "spinner" }), "Reading the regions, the networks and your permissions. " +
        "This takes about half a minute. It changes nothing.")];
  }
  const found = form.found;
  if (found.failed) {
    return [el("h1", {}, "The wizard could not read your AWS account."), notice(),
      buttons(button("Back", "secondary", () => go("signin")),
        button("Try again", "primary", () => { form.found = null; draw(); }))];
  }
  if (form.place !== "" && form.place !== NEW_NETWORK && !form.reach[form.place]) probe(form.place);
  const reach = form.reach[form.place];
  const anyway = reach && reach.status !== "reachable" && reach.status !== "testing";
  return [
    el("h1", {}, "Choose the network of the control plane."),
    el("p", { class: "lead" }, "The control plane has no public address. It needs private subnets with outbound " +
      "access in two availability zones, in a network of this account or one that another account shares with " +
      "it, and a private path for you to reach it. The wizard read your account and proposes a network. It " +
      "changed nothing."),
    regionField(found),
    form.surveying ? el("p", {}, el("span", { class: "spinner" }), "Reading the region…") : null,
    el("div", { class: "choices", role: "radiogroup", "aria-label": "Network" },
      found.networks.map((network) => networkChoice(network, found)), newNetworkChoice(found)),
    usedBlock(found),
    el("h2", {}, "Why the wizard proposes this"),
    el("ul", {}, found.placement.reasons.map((reason) => el("li", {}, reason))),
    reachBlock(),
    accessBlock(),
    rightsBlock(found),
    notice(),
    buttons(
      button("Back", "secondary", () => go("signin")),
      button("Read the account again", "secondary", () => survey(found.region), form.surveying),
      button(form.place === NEW_NETWORK ? "Use a new network" : anyway ? "Use this network anyway" : "Use this network",
        "primary", savePlace, form.surveying || form.place === "" || movesEnvironment(found))),
  ];
}

// ---------------------------------------------------------------- 6. names and tags

// loadingDetails says that the page reads the details: a draw meanwhile does not read them again, so that a late
// answer does not replace the choices that the person made after the first one.
let loadingDetails = false;

async function loadDetails() {
  if (loadingDetails) return;
  loadingDetails = true;
  try {
    const details = await call("GET", "/api/aws/details");
    const state = view.state;
    const delegated = details.zones.filter((zone) => zone.delegated);
    form.zone = [state.zone_id, details.saved_zone].find((id) => delegated.some((zone) => zone.id === id)) ??
      delegated[0]?.id ?? "";
    const keys = new Set([...(details.launch.required_tags ?? []), ...details.saved_tag_keys, ...(state.tag_keys ?? [])]);
    form.tags = [...keys].toSorted().map((key) => ({ key, value: "" }));
    form.fromCheckout = details.from_checkout;
    form.checkout = details.checkout;
    form.nanos = details.nanos;
    form.databaseClass = state.database_class || details.saved_database_class || details.database_classes[0].class;
    form.backupDays = state.backup_days || details.saved_backup_days || 7;
    // An environment that exists keeps its choice of a standby; a new one follows its purpose until the person chooses.
    const multiAZ = state.multi_az ?? details.saved_multi_az;
    form.multiAZChosen = multiAZ !== undefined && multiAZ !== null;
    form.multiAZ = form.multiAZChosen ? multiAZ : purposeOf(details, form.databaseClass) === "production";
    form.details = details;
  } catch (error) {
    form.details = { failed: true };
    fail(error);
    return;
  } finally {
    loadingDetails = false;
  }
  draw();
}

function zoneChoice(zone) {
  const selected = form.zone === zone.id;
  return el("label", { class: `choice${selected ? " is-selected" : ""}${zone.delegated ? "" : " is-disabled"}` },
    el("input", { type: "radio", name: "zone", value: zone.id, checked: selected, disabled: !zone.delegated,
      onchange: () => { form.zone = zone.id; draw(); } }),
    el("span", { class: "choice-title" }, zone.name, zone.delegated ? null : el("span", { class: "tag" }, "not delegated")),
    el("span", { class: "choice-text" }, `${zone.id}. `, zone.delegated
      ? `The control plane gets src-${view.state.env}.${zone.name} and Keycloak src-${view.state.env}-idp.${zone.name}.`
      : `It cannot hold the names: ${zone.reason}.`));
}

const PURPOSES = { test: "Test", production: "Production" };
const PURPOSE_TEXT = { test: "The smaller class, for a test environment.", production: "Twice the memory, for production." };

const purposeOf = (details, databaseClass) =>
  details.database_classes.find((option) => option.class === databaseClass)?.purpose ?? "test";

function databaseChoice(option) {
  const selected = form.databaseClass === option.class;
  return el("label", { class: `choice${selected ? " is-selected" : ""}` },
    el("input", { type: "radio", name: "database-class", value: option.class, checked: selected,
      onchange: () => {
        form.databaseClass = option.class;
        if (!form.multiAZChosen) form.multiAZ = option.purpose === "production";
        draw();
      } }),
    el("span", { class: "choice-title" }, PURPOSES[option.purpose] ?? option.purpose),
    el("span", { class: "choice-text" }, el("code", {}, option.class), `. ${PURPOSE_TEXT[option.purpose] ?? ""} ` +
      `${option.hourly_usd} USD each hour, about ${money(option.weekly_usd)} USD each week.`));
}

// multiAZBlock offers a standby database in a second zone, with what it adds to the price of the chosen class. It is
// on by default for production and off for a test environment.
function multiAZBlock(details) {
  const option = details.database_classes.find((item) => item.class === form.databaseClass) ?? details.database_classes[0];
  return [
    el("label", { class: "check" },
      el("input", { type: "checkbox", checked: form.multiAZ,
        onchange: (event) => { form.multiAZ = event.target.checked; form.multiAZChosen = true; draw(); } }),
      " A standby database in a second zone (Multi-AZ)"),
    el("p", { class: "help" }, "The standby takes over when the database or its zone fails, after a minute or two. " +
      `It adds about ${money(option.multi_az_extra_weekly_usd)} USD each week to ${option.class}: about twice the ` +
      "price of the database. RDS adds or removes it later without a restart."),
  ];
}

// databaseBlock chooses the class of the database by the purpose of the environment, with the price of each, and
// says how its storage grows.
function databaseBlock(details) {
  const storage = details.database_storage;
  return [
    el("h2", {}, "Environment for"),
    el("div", { class: "choices", role: "radiogroup", "aria-label": "Environment for" },
      details.database_classes.map(databaseChoice)),
    ...multiAZBlock(details),
    el("p", { class: "help" }, `The database starts with ${storage.gib} GiB of storage, and RDS grows it by itself up ` +
      `to ${storage.limit_gib} GiB: ${money(storage.monthly_usd)} USD a month now, at most ` +
      `${money(storage.limit_monthly_usd)} USD a month. A later run can change the class in place; the database is ` +
      "then away for a few minutes."),
    el("label", { class: "field" }, "Days of automatic backups",
      el("input", { type: "number", min: "7", max: "35", step: "1", value: String(form.backupDays),
        oninput: (event) => { form.backupDays = Number(event.target.value); } }),
      el("span", { class: "help" }, "7 to 35. RDS keeps a backup of each day and can bring the database back to any " +
        "second of these days. Backups up to the size of the database are free; more cost 0.095 USD per GiB each " +
        "month.")),
  ];
}

function launchText(details) {
  if (details.launch_error) return `The dry run of a launch did not answer: ${details.launch_error}. Add the tags that your organization requires.`;
  const launch = details.launch;
  if (launch.allowed) return "A dry run of a launch passed without tags: your organization requires none on a launch.";
  if (launch.required_tags.length > 0) {
    return `A dry run of a launch was refused. The rule names the tags ${launch.required_tags.join(", ")}. Give their values.`;
  }
  return `A dry run of a launch was refused: ${launch.reason}. Add the tags that your organization requires.`;
}

// policyRule is the rule of the tag policy of the organization for a key. The policy names a key in any case.
const policyRule = (policy, key) => (policy?.rules ?? []).find((rule) => rule.key.toLowerCase() === key.toLowerCase());

// policyText says what the tag policy of the organization allows for a key, and where AWS refuses the rest.
function policyText(rule, key) {
  const values = rule.any_value ? "any value" : rule.values.length === 0 ? "no value"
    : rule.values.join(", ") + (rule.values.some((value) => value.includes("*")) ? " (* stands for any text)" : "");
  const enforced = rule.enforced_for.length > 0
    ? ` AWS refuses another value on ${rule.enforced_for.join(", ")}.` : " AWS accepts another value and reports it.";
  const keyCase = rule.key === key ? "" : ` The policy writes the key ${rule.key}.`;
  return `The tag policy of your organization allows ${values}.${enforced}${keyCase}`;
}

function tagRow(tag, index, saved, policy) {
  const rule = policyRule(policy, tag.key);
  const choices = (rule?.values ?? []).filter((value) => !value.includes("*"));
  return el("div", { class: "tag-row" },
    el("label", { class: "field" }, tag.key,
      el("input", { type: "text", value: tag.value, autocomplete: "off", spellcheck: "false",
        list: choices.length > 0 ? `tag-values-${index}` : null,
        placeholder: saved.includes(tag.key) ? "keep the value of home.tfvars" : "value",
        oninput: (event) => { form.tags[index].value = event.target.value; } }),
      choices.length > 0
        ? el("datalist", { id: `tag-values-${index}` }, choices.map((value) => el("option", { value }))) : null,
      rule ? el("span", { class: "help" }, policyText(rule, tag.key)) : null),
    button("Remove the tag", "secondary", () => { form.tags.splice(index, 1); draw(); }));
}

function drawDetails() {
  if (form.details === null) {
    loadDetails();
    return [el("h1", {}, "Looking at your zones and tags"),
      el("p", {}, el("span", { class: "spinner" }), "Reading the public zones and making a dry run of a launch. " +
        "This changes nothing.")];
  }
  const details = form.details;
  if (details.failed) {
    return [el("h1", {}, "The wizard could not read your zones."), notice(),
      buttons(button("Back", "secondary", () => go("key")),
        button("Try again", "primary", () => { form.details = null; draw(); }))];
  }
  return [
    el("h1", {}, "Choose the names and the tags."),
    el("p", { class: "lead" }, "S.R.C. puts two names in a public zone of your account, with a certificate, and puts " +
      "the tags that your organization requires on each resource and on each launch. The wizard read your account " +
      "and changed nothing."),
    el("h2", {}, "Zone of the names"),
    details.zones_error ? el("div", { class: "notice notice-error" }, details.zones_error) : null,
    details.zones.length === 0 && !details.zones_error
      ? el("div", { class: "notice notice-warning" }, "The account has no public zone. Create one in Route 53 first.") : null,
    el("div", { class: "choices choices-list", role: "radiogroup", "aria-label": "Zone" }, details.zones.map(zoneChoice)),
    el("h2", {}, "Tags that your organization requires"),
    el("p", { class: "help" }, launchText(details), " The values stay on this machine and in your account: no log shows them."),
    details.tag_policy.known ? null : el("div", { class: "notice notice-warning" }, details.tag_policy.note, "."),
    form.tags.map((tag, index) => tagRow(tag, index, details.saved_tag_keys, details.tag_policy)),
    el("div", { class: "tag-row" },
      el("label", { class: "field" }, "Another tag",
        el("input", { type: "text", value: form.newTag, autocomplete: "off", spellcheck: "false", placeholder: "key",
          oninput: (event) => { form.newTag = event.target.value; } })),
      button("Add the tag", "secondary", () => {
        const key = form.newTag.trim();
        if (key !== "" && !form.tags.some((tag) => tag.key === key)) form.tags.push({ key, value: "" });
        form.newTag = "";
        draw();
      })),
    databaseBlock(details),
    el("h2", {}, "What the installer deploys"),
    deployChoice(details),
    el("label", { class: "field" }, "Release of the Nanos kernel",
      el("input", { type: "text", value: form.nanos, autocomplete: "off", spellcheck: "false",
        oninput: (event) => { form.nanos = event.target.value; } }),
      el("span", { class: "help" }, "The machine image of the control plane boots this kernel. A release brings " +
        "its image with its own kernel; another release of Nanos is for development and needs ops on this machine.")),
    el("p", { class: "help" }, `The inputs go to ${details.directory}/home.tfvars, readable only by you.`),
    notice(),
    buttons(
      button("Back", "secondary", () => go("key")),
      button("Continue", "primary", saveDetails, form.zone === "")),
  ];
}

// deployChoice says what the installer deploys: the release of this app, or for development a build from a
// checkout. A development build has no release and always builds from the checkout.
function deployChoice(details) {
  const field = el("label", { class: "field" }, "Checkout of S.R.C. (development)",
    el("input", { type: "text", value: form.checkout, autocomplete: "off", spellcheck: "false",
      oninput: (event) => { form.checkout = event.target.value; } }),
    el("span", { class: "help" }, "The installer builds the runner image, the control plane and the images of the " +
      "application from this directory, for linux/arm64, with Docker, make, git and pnpm on this machine."));
  const running = view.core_version ? el("p", { class: "help" }, "The control plane that runs in the account is " +
    `${view.core_version}.`) : null;
  if (!details.release) {
    return [el("p", { class: "help" }, "This program is a development build: it brings no release, so the " +
      "installer builds from a checkout."), running, field];
  }
  return [
    el("p", { class: "help" }, `This app is the release ${details.release}. The installer copies the runner image ` +
      "and the images of the application of this release by their digests, and makes the machine image of the " +
      "control plane from the core of the same release. It needs no Docker and no checkout."),
    running,
    el("label", { class: "check" },
      el("input", { type: "checkbox", checked: form.fromCheckout,
        onchange: (event) => { form.fromCheckout = event.target.checked; draw(); } }),
      " Build from a checkout of S.R.C. (development)"),
    form.fromCheckout ? field : null,
  ];
}

async function saveDetails() {
  const tags = Object.fromEntries(form.tags.map((tag) => [tag.key, tag.value]));
  try {
    await call("POST", "/api/aws/details", { zone_id: form.zone, tags, from_checkout: form.fromCheckout,
      checkout: form.checkout, nanos: form.nanos, database_class: form.databaseClass, backup_days: form.backupDays,
      multi_az: form.multiAZ });
    form.tags = form.tags.map((tag) => ({ key: tag.key, value: "" }));
    await refresh();
    go("review");
  } catch (error) { fail(error); }
}

// ---------------------------------------------------------------- 7. review

// reviewing says that a review runs: a draw while it runs does not start another one. rechecked says that the page ran
// the review once more on this visit because its check of the account was not there.
let reviewing = false;
let rechecked = false;

async function startReview() {
  if (reviewing) return;
  reviewing = true;
  form.downgrade = false;
  try {
    await call("POST", "/api/review");
    await refresh();
    reviewing = false;
    draw();
  } catch (error) {
    reviewing = false;
    fail(error);
  }
}

const money = (value) => value.toFixed(2);

function drawReview() {
  if (targetOf() === "aws") return drawAwsReview();
  if (targetOf() === "gcp") return drawGcpReview();
  const reviewed = (view.review ?? []).length > 0;
  if (!reviewed && !message) startReview();
  return [
    el("h1", {}, reviewed ? "This is what the wizard will create." : "Working out what will be created"),
    el("p", { class: "lead" }, "The wizard starts the control plane on this machine. The control plane " +
      "then plans these parts and asks you before it creates them."),
    modelFact(),
    reviewed ? el("table", {},
      el("thead", {}, el("tr", {}, el("th", {}, "Part"), el("th", {}, "Type"))),
      el("tbody", {}, view.review.map((change) => el("tr", {},
        el("td", {}, change.id), el("td", {}, el("code", {}, change.type)))))) : null,
    notice(),
    buttons(
      button("Back", "secondary", () => go("key")),
      button("Start the control plane", "primary", startDeploy, !reviewed || jobRunning())),
  ];
}

function priceTable(plan) {
  return [
    el("h2", {}, "Price of one week"),
    el("table", {},
      el("thead", {}, el("tr", {}, el("th", {}, "Item"),
        el("th", { class: "num" }, "USD each hour"), el("th", { class: "num" }, "USD each week"))),
      el("tbody", {}, plan.prices.lines.map((line) => el("tr", {},
        el("td", {}, `${line.item}, `, el("code", {}, line.size)),
        el("td", { class: "num" }, String(line.hourly_usd)), el("td", { class: "num" }, money(line.weekly_usd))))),
      el("tfoot", {}, el("tr", {}, el("td", { colspan: "2" }, "One week, about"),
        el("td", { class: "num" }, money(plan.weekly_usd))))),
    el("p", { class: "help" }, `List prices of ${plan.prices.region}, read on ${plan.prices.checked}, with no tax ` +
      `and no data transfer. Not in the estimate: ${plan.not_priced.join("; ")}. AWS bills you, not this project.`),
  ];
}

// preflightBlock shows what the review found in the account: the free addresses of the
// chosen subnets, the quotas of the region and the names of the run.
function preflightBlock(preflight, reviewed) {
  if (!reviewed || (!preflight && reviewing)) {
    return el("p", { class: "block" }, el("span", { class: "spinner" }),
      "Checking the account: the free addresses of the subnets, the quotas and the names.");
  }
  if (!preflight) {
    return el("div", { class: "notice notice-warning", role: "status" },
      el("strong", {}, `${runLabel()} waits for the check of the account. `),
      "The review has not checked the free addresses of the subnets, the quotas and the names yet.",
      buttons(button("Check the account", "secondary", startReview, jobRunning())));
  }
  const mark = (ok, text) => el("td", { class: ok ? "num ok" : "num bad" }, text);
  const rooms = preflight.skipped ? [el("p", { class: "block" }, preflight.skipped)] : [
    el("h2", {}, "Free addresses"),
    el("table", {},
      el("thead", {}, el("tr", {}, el("th", {}, "Subnet"), el("th", {}, "Zone"),
        el("th", { class: "num" }, "Free"), el("th", { class: "num" }, "Each subnet needs"))),
      el("tbody", {}, preflight.subnets.map((subnet) => el("tr", {},
        el("td", {}, el("code", {}, subnet.id)), el("td", {}, subnet.zone),
        mark(subnet.free >= preflight.need_each, String(subnet.free)),
        el("td", { class: "num" }, String(preflight.need_each))))),
      el("tfoot", {}, el("tr", {}, el("td", { colspan: "2" }, "Together"),
        mark(preflight.free_total >= preflight.need_total, String(preflight.free_total)),
        el("td", { class: "num" }, `${preflight.need_total} in all`)))),
    el("details", { class: "block" }, el("summary", {}, "How the run uses addresses"),
      el("table", {},
        el("thead", {}, el("tr", {}, el("th", {}, "Part"), el("th", { class: "num" }, "In each subnet"),
          el("th", { class: "num" }, "In one subnet"))),
        el("tbody", {}, preflight.uses.map((use) => el("tr", {}, el("td", {}, use.what),
          el("td", { class: "num" }, String(use.each_subnet)), el("td", { class: "num" }, String(use.anywhere))))))),
    el("h2", {}, "Quotas of the region"),
    el("table", {},
      el("thead", {}, el("tr", {}, el("th", {}, "Quota"), el("th", { class: "num" }, "In use"),
        el("th", { class: "num" }, "Quota"), el("th", { class: "num" }, "The run adds"))),
      el("tbody", {}, preflight.quotas.map((quota) => el("tr", {},
        el("td", {}, `${quota.name} `, el("code", {}, quota.code)),
        mark(quota.used + quota.need <= quota.limit, String(quota.used)),
        el("td", { class: "num" }, String(quota.limit)), el("td", { class: "num" }, String(quota.need)))))),
  ];
  return [
    ...rooms,
    ...preflight.notes.map((text) => el("p", { class: "help" }, text)),
    el("h2", {}, "Names"),
    el("table", {},
      el("thead", {}, el("tr", {}, el("th", {}, "Kind"), el("th", {}, "Name"), el("th", {}, "State"))),
      el("tbody", {}, preflight.names.map((name) => el("tr", {},
        el("td", {}, name.what), el("td", {}, el("code", {}, name.name)),
        el("td", { class: name.state === "taken" ? "bad" : "ok" }, NAME_STATES[name.state] ?? name.state))))),
    preflight.blocked.length > 0 ? el("div", { class: "notice notice-warning", role: "alert" },
      el("strong", {}, `The account has no room for the run. ${runLabel()} cannot start.`),
      el("ul", {}, preflight.blocked.map((reason) => el("li", {}, reason)))) : null,
    preflight.blocked.length > 0 ? buttons(button("Check again", "secondary", startReview, jobRunning())) : null,
  ];
}

const NAME_STATES = { free: "Free", ours: "Made by this environment", taken: "Taken" };

function drawAwsReview() {
  const plan = view.aws_plan;
  if (!plan) {
    return [el("h1", {}, "The network is not chosen."),
      el("p", { class: "lead" }, "The review needs the sign-in and the network of the control plane."),
      buttons(button("Back", "secondary", () => go("where")))];
  }
  const reviewed = (view.review ?? []).length > 0;
  if (!reviewed && !message) startReview();
  // A review whose check of the account is not there runs once more, so the page draws the result when it arrives.
  if (reviewed && !view.preflight && plan.blocked.length === 0 && !rechecked && !message) {
    rechecked = true;
    startReview();
  }
  const state = view.state;
  const tags = (state.tag_keys ?? []).length > 0 ? `${state.tag_keys.join(", ")} (values not shown)` : "None";
  const label = runLabel();
  return [
    el("h1", {}, view.upgrade ? "This is what the run changes in your AWS account." :
      "This is what S.R.C. creates in your AWS account."),
    el("p", { class: "lead" }, `${plan.network} ${plan.access}`),
    el("dl", { class: "facts" },
      el("div", {}, el("dt", {}, "Account"), el("dd", {}, state.account)),
      el("div", {}, el("dt", {}, "Region"), el("dd", {}, state.region)),
      el("div", {}, el("dt", {}, "Zone"), el("dd", {}, state.zone_name || "Not chosen")),
      el("div", {}, el("dt", {}, "Required tags"), el("dd", {}, tags)),
      el("div", {}, el("dt", {}, "Language model"), el("dd", {}, MODELS[state.key_choice] ?? "Not chosen")),
      approversFact(),
      el("div", {}, el("dt", {}, "Nanos kernel"), el("dd", {}, state.nanos || "The kernel of the release"))),
    el("p", { class: "block" }, el("strong", {}, "Language model. "), plan.model),
    view.upgrade ? reviewTable(view.review) : [continueNotice(view.review),
      el("table", {},
        el("thead", {}, el("tr", {}, el("th", {}, "Resource"), el("th", {}, "What it is"))),
        el("tbody", {}, plan.creates.map((item) => el("tr", {},
          el("td", {}, item.what), el("td", {}, item.detail)))))],
    el("p", { class: "block" }, "Every resource carries the tag ", el("code", {}, `${plan.tag_key}=${plan.tag_value}`),
      `. ${label} shows each plan of the home stack before it applies it, and refuses a plan that imports a ` +
      "resource or changes one without this tag. Remove, on the last page, deletes everything that Create made " +
      "and checks that nothing is left."),
    priceTable(plan),
    el("h2", {}, `What ${label} does`),
    el("ol", { class: "steps job-steps" }, view.install_steps.map((title) => el("li", {}, title))),
    el("p", { class: "help" }, `Each step can run again. When one fails, fix the cause and press ${label} again: it ` +
      `goes on from that step. Nothing starts before you press ${label}.`),
    plan.blocked.length > 0 ? el("div", { class: "notice notice-warning" },
      el("strong", {}, `${label} cannot start yet.`), plan.blocked.join("; "), ".") : null,
    plan.blocked.length > 0 ? null : preflightBlock(view.preflight, reviewed),
    downgradeBlock(view.review),
    jobRunning() ? el("p", { class: "help" }, `${label} can start when the task of the wizard that runs ends.`) : null,
    notice(),
    buttons(
      button("Back", "secondary", () => go("details")),
      button(label, "primary", startDeploy, !reviewed || plan.blocked.length > 0 || !view.preflight ||
        view.preflight.blocked.length > 0 || (downgradeLine(view.review) && !form.downgrade) || jobRunning())),
  ];
}

// downgradeLine is the line of the review that replaces the control plane with an older release, or nothing.
const downgradeLine = (review) => (review ?? []).find((change) => change.action === "Downgrade");

// downgradeBlock asks the person to confirm a downgrade of the control plane before the run can start.
function downgradeBlock(review) {
  const line = downgradeLine(review);
  if (!line) return null;
  return el("div", { class: "notice notice-warning" },
    el("strong", {}, "This app is older than the control plane that runs. "), line.id,
    el("label", { class: "check" },
      el("input", { type: "checkbox", checked: form.downgrade,
        onchange: (event) => { form.downgrade = event.target.checked; draw(); } }),
      " Replace the control plane with this older release"));
}

// reviewTable shows what a run on an installation that exists does to each part: the
// images that it builds, the instance of the core that it replaces, the inputs that it
// changes and the parts that it keeps.
function reviewTable(review) {
  return el("table", {},
    el("thead", {}, el("tr", {}, el("th", {}, "Action"), el("th", {}, "Part"))),
    el("tbody", {}, review.map((change) => el("tr", {},
      el("td", {}, el("span", { class: `action action-${change.action.toLowerCase()}` }, change.action)),
      el("td", {}, change.id)))));
}

// continueNotice says what an earlier run that stopped finished, when the record shows it.
function continueNotice(review) {
  const line = (review ?? []).find((change) => change.action === "Continue");
  return line ? el("div", { class: "notice" }, el("strong", {}, "Continue"), line.id) : null;
}

// ---------------------------------------------------------------- 8. create

// reviewAgain goes back to the review after a run that stopped. The page makes a new review,
// because the record of the installer holds what the run finished.
function reviewAgain() {
  view.review = null;
  go("review");
}

async function startDeploy() {
  try {
    await call("POST", "/api/deploy", targetOf() === "aws" ? { downgrade: form.downgrade } : undefined);
    await refresh();
    go("create");
    watchJob(async () => {
      if (targetOf() === "aws") return showControlPlane();
      return go(targetOf() === "gcp" ? "gcp-done" : "handover");
    });
  } catch (error) { fail(error); }
}

// plansBlock shows the summary of each plan of the home stack that the job made. The
// installer shows each one before it applies it, and refuses a plan that changes a resource
// that this environment did not create.
function plansBlock(job) {
  if (!job || (job.plans ?? []).length === 0) return null;
  return [
    el("h2", {}, "Plans of the home stack"),
    el("table", {},
      el("thead", {}, el("tr", {}, el("th", {}, "Plan"), el("th", { class: "num" }, "To add"),
        el("th", { class: "num" }, "To change"), el("th", { class: "num" }, "To destroy"))),
      el("tbody", {}, job.plans.map((plan) => el("tr", {}, el("td", {}, plan.title),
        el("td", { class: "num" }, String(plan.add)), el("td", { class: "num" }, String(plan.change)),
        el("td", { class: "num" }, String(plan.destroy)))))),
  ];
}

// coreBlock shows what the installer last saw of the core while phase 2 runs: the instance
// that the auto scaling group launched, its state in the group and in EC2, its target in the
// load balancer and the last lines of its console. The installer stops phase 2 when the
// console shows a crash or the core exits.
function coreBlock(job) {
  const core = job?.core;
  if (!core) return null;
  const group = core.instance ? [core.lifecycle, core.health].filter(Boolean).join(", ") : "No instance launched yet";
  return [
    el("h2", {}, "The core"),
    el("p", {}, `The installer looked at ${new Date(core.checked).toLocaleTimeString()}.`),
    el("dl", { class: "facts" },
      el("div", {}, el("dt", {}, "Instance"), el("dd", {}, core.instance || core.group)),
      el("div", {}, el("dt", {}, "Auto scaling group"), el("dd", {}, group)),
      el("div", {}, el("dt", {}, "EC2"), el("dd", {}, core.instance ? core.state : "Not launched")),
      el("div", {}, el("dt", {}, "Load balancer"), el("dd", {}, core.target || "Not registered"))),
    core.console.length > 0
      ? el("div", { class: "log", tabindex: "0", "aria-label": "Console of the core" }, core.console.join("\n"))
      : el("p", {}, core.instance ? "The console of the instance is empty so far." : null),
  ];
}

// jobSteps shows the steps of the installer or of the removal and how far the job is.
function jobSteps(job) {
  if (!job || job.steps.length === 0) return null;
  const done = job.status === "done";
  return el("ol", { class: "steps job-steps", "aria-label": "Progress" }, job.steps.map((title, index) => {
    let state = "";
    if (done || index < job.current) state = "is-done";
    else if (index === job.current) state = job.status === "failed" ? "is-failed" : "is-current";
    return el("li", { class: state }, title);
  }));
}

function drawCreate() {
  const failed = view.job?.status === "failed";
  if (targetOf() === "gcp") return drawGcpCreate();
  if (targetOf() === "aws") {
    const label = runLabel();
    const running = view.upgrade ? "Applying the changes in your AWS account" : "Creating S.R.C. in your AWS account";
    return [
      el("h1", {}, failed ? "The installation stopped." : running),
      el("p", { class: "lead" }, failed
        ? `Fix the cause that the log names, then press ${label} again. It goes on from the step that failed.`
        : view.upgrade
          ? "This takes a while: the images and the start of the new core take the longest. The wizard goes on " +
            "when you close this page."
          : "This takes a while: the database, the images and the first start of the control plane take the " +
            "longest. The wizard goes on when you close this page."),
      jobSteps(view.job),
      signInAgainBlock(),
      plansBlock(view.job),
      coreBlock(view.job),
      jobBlock(),
      notice(),
      failed ? buttons(button("Back to the review", "secondary", reviewAgain),
        button(`${label} again`, "primary", startDeploy, jobRunning())) : null,
      failed ? removeBlock("Or remove what Create made so far") : null,
    ];
  }
  return [
    el("h1", {}, failed ? "The start stopped." : "Starting the control plane"),
    el("p", { class: "lead" }, "This takes less than a minute."),
    jobBlock(),
    notice(),
    failed ? buttons(button("Back to the review", "secondary", () => go("review"))) : null,
  ];
}

// ---------------------------------------------------------------- 9. done and remove

// drawDone is the page of the control plane on AWS: the first page of the wizard for an environment that is
// installed, and the page after Create. It needs no AWS sign-in: the wizard checks the dashboard from this machine
// and reads the passwords from the state of the home stack on this machine. Change or upgrade… and Remove… ask for
// the sign-in when the person chooses them.
function drawDone() {
  const result = view.state.result;
  if (!view.state.installed || !result) {
    return [el("h1", {}, "S.R.C. is not installed in your AWS account."),
      buttons(button("Back to the review", "secondary", () => go("review")))];
  }
  if (keycloak.passwords === null) loadPasswords();
  const up = view.dashboard_up;
  const release = view.dashboard_version || view.core_version;
  return [
    el("h1", {}, up ? "Your control plane runs." : "Your control plane does not answer."),
    up ? el("p", { class: "lead" }, "S.R.C. runs in your AWS account. On its first start, the control plane plans " +
      "the first deployment and waits for your approval. You reach it through the private path from this machine " +
      "into the network, which the installer tested.") : notAnswering(),
    el("dl", { class: "facts" },
      el("div", {}, el("dt", {}, "Dashboard"), el("dd", {}, view.dashboard_url)),
      release ? el("div", {}, el("dt", {}, "Release of the control plane"), el("dd", {}, release)) : null,
      approversFact(),
      el("div", {}, el("dt", {}, "Price of one week, about"), el("dd", {}, `${money(result.weekly_usd)} USD`))),
    buttons(
      up ? null : button(checking ? "Checking…" : "Check again", "primary", checkAgain, checking),
      openDashboard(up ? "primary" : "secondary")),
    el("h2", {}, "Sign in to the dashboard"),
    el("p", { class: "help" }, `Open the dashboard: it opens in ${view.in_app ? "your browser" : "a new tab"} and ` +
      "sends you to the sign-in page of Keycloak. Sign in there with one of these usernames and its password. The " +
      "wizard reads the passwords from the state of the home stack on this machine."),
    passwordRows(result),
    notice(),
    el("h2", {}, "Change or remove"),
    el("p", { class: "help" }, "Change or upgrade… opens the review of a new run with the release of this app and " +
      "the inputs of the last run. It says what the run copies, builds, replaces, changes and keeps. To change an " +
      "input, such as the Nanos kernel or a build from a checkout, go back from the review. Nothing starts before " +
      "you press Apply changes. Remove… deletes everything that Create made. Both need your AWS sign-in: the " +
      "wizard asks for it when it has none."),
    buttons(button("Change or upgrade…", "secondary", () => openWithSignIn("review"), jobRunning()),
      button("Remove…", "secondary", () => openWithSignIn("remove"), jobRunning())),
  ];
}

// openDashboard links to the dashboard in a new window. In a terminal it is a tab of the browser. In the app it is
// the default browser: the app shows only the pages of this machine, and the dashboard signs in with Keycloak, on
// another host. The wizard stays where it is.
function openDashboard(kind) {
  return el("a", { class: `btn-${kind}`, href: view.dashboard_url, target: "_blank", rel: "noopener" },
    "Open the dashboard");
}

// notAnswering says that the dashboard does not answer from this machine, why, and what to check.
function notAnswering() {
  const url = view.dashboard_url;
  return el("div", { class: "notice notice-warning", role: "alert" },
    el("strong", {}, `This machine got no answer from ${url}/healthz: ${view.dashboard_error || "no reason"}.`),
    "Check these, then press Check again:",
    el("ul", {},
      el("li", {}, "The private path from this machine into the network, which the installer tested: for example, " +
        "that the VPN is on."),
      el("li", {}, `The address of the dashboard, ${url}: its name must lead to the load balancer in the network.`),
      el("li", {}, "When the load balancer answers but the control plane does not, the console of EC2 shows the log " +
        "of the instance of the core (Get system log).")),
    checkedAt ? `Checked at ${checkedAt}.` : null);
}

// checking says that Check again waits for the answer, and checkedAt is the time of its last answer.
let checking = false;
let checkedAt = "";

async function checkAgain() {
  checking = true;
  draw();
  try {
    await refresh(true);
    checkedAt = clock();
  } catch (error) {
    message = { kind: "error", text: error.message };
  }
  checking = false;
  draw();
}

// showControlPlane opens the page of the control plane after a run on AWS, with a new check of the dashboard: the
// last check can be from the time when the run replaced the core.
async function showControlPlane() {
  try {
    await refresh(true);
  } catch (error) {
    fail(error);
    return;
  }
  go("done");
}

// keycloak holds the passwords of the two users of Keycloak while Done shows them. The page
// loads them when Done opens; they never go into the state of the wizard.
const keycloak = { passwords: null, shown: {}, copied: null };

function forgetPasswords() {
  keycloak.passwords = null;
  keycloak.shown = {};
  keycloak.copied = null;
}

async function loadPasswords() {
  keycloak.passwords = {};
  try {
    const [admin, approver] = await Promise.all(["admin", "approver"].map((user) =>
      call("POST", "/api/aws/password", { user })));
    keycloak.passwords = { admin: admin.password, approver: approver.password };
  } catch (error) {
    keycloak.passwords = { error: error.message };
  }
  if (step === "done") draw();
}

function passwordRows(result) {
  const failed = keycloak.passwords?.error;
  if (failed) {
    return el("div", { class: "notice notice-error", role: "alert" }, `The passwords did not load: ${failed}`,
      buttons(button("Try again", "secondary", () => { forgetPasswords(); draw(); })));
  }
  return [passwordRow("admin", "Admin username", result.admin_email),
    passwordRow("approver", "Approver username", result.approver_email)];
}

// passwordRow shows a user of Keycloak with the password in a protected field, Show and Copy.
function passwordRow(user, title, email) {
  const password = keycloak.passwords?.[user] ?? "";
  const shown = keycloak.shown[user] === true;
  const field = el("input", { type: shown ? "text" : "password", readonly: true, autocomplete: "off",
    spellcheck: "false", "aria-label": `Password of ${email}`, placeholder: password ? null : "Loading…" });
  field.value = password;
  const copied = keycloak.copied?.user === user ? keycloak.copied : null;
  return el("div", { class: "password-row", "data-user": user },
    el("div", { class: "password-user" }, el("span", { class: "password-title" }, title),
      el("span", { class: "password-email" }, email)),
    field,
    el("button", { type: "button", class: "btn-secondary", disabled: !password,
      "aria-label": `${shown ? "Hide" : "Show"} the password of the ${user}`,
      onclick: () => { keycloak.shown[user] = !shown; draw(); } }, shown ? "Hide" : "Show"),
    el("button", { type: "button", class: "btn-secondary", disabled: !password,
      "aria-label": `Copy password of the ${user}`, onclick: () => copyPassword(user) }, "Copy password"),
    el("span", { class: `password-status${copied?.failed ? " is-failed" : ""}`, role: "status" }, copied?.text));
}

// copyPassword writes the password to the clipboard in the click itself, with no wait before
// it: WebKit allows a write to the clipboard only during a click. The field is a password
// field, which a browser does not copy from, so the value goes to the clipboard directly.
// When the clipboard refuses, the page shows the password selected for ⌘C.
function copyPassword(user) {
  const copied = navigator.clipboard?.writeText(keycloak.passwords[user]) ??
    Promise.reject(new Error("this page has no clipboard"));
  copied.then(() => {
    keycloak.copied = { user, text: "Copied." };
    draw();
  }, () => {
    keycloak.shown[user] = true;
    keycloak.copied = { user, failed: true,
      text: "Copy did not work here. The password is selected: press ⌘C or Ctrl+C." };
    draw();
    main.querySelector(`.password-row[data-user="${user}"] input`)?.select();
  });
}

// removeBlock asks for the name of the environment before Remove. Typing changes only the
// button, so that the field keeps the focus. back is a button before Remove, or null.
function removeBlock(title, back = null) {
  const env = view.state.env;
  const remove = button(`Remove ${env}`, "danger", startRemove, form.confirm !== env || jobRunning());
  const price = view.final_snapshot;
  return [
    title ? el("h2", {}, title) : null,
    el("p", { class: "help" }, "Remove deletes everything that Create made, in the order of the teardown, and checks at " +
      `the end that nothing is left. Type ${env} to confirm.`),
    el("label", { class: "check" },
      el("input", { type: "checkbox", checked: form.finalSnapshot,
        onchange: (event) => { form.finalSnapshot = event.target.checked; } }),
      " Keep a final snapshot of the database"),
    el("p", { class: "help" }, "The snapshot keeps the history of the control plane until you delete it in RDS. It " +
      `costs ${price.gib_monthly_usd.toFixed(3)} USD per GiB each month: at most ${money(price.monthly_usd)} USD a ` +
      `month for the ${price.gib} GiB that the database starts with, more when its storage grew.`),
    el("label", { class: "field" }, "Name of the environment",
      el("input", { type: "text", value: form.confirm, autocomplete: "off", spellcheck: "false",
        oninput: (event) => {
          form.confirm = event.target.value;
          remove.disabled = form.confirm !== env || jobRunning();
        } })),
    buttons(back, remove),
  ];
}

async function startRemove() {
  try {
    await call("POST", "/api/aws/remove", { env: form.confirm, final_snapshot: form.finalSnapshot });
    form.confirm = "";
    await refresh();
    go("remove");
    watchJob();
  } catch (error) { fail(error); }
}

// drawRemove asks for the name of the environment before a removal, then shows the removal.
function drawRemove() {
  if (view.job?.name !== "remove") return drawRemoveConfirm();
  const status = view.job.status;
  const where = targetOf() === "gcp" ? "your Google Cloud project" : "your AWS account";
  const title = { running: `Removing S.R.C. from ${where}`, failed: "The removal stopped.",
    done: `S.R.C. is removed from ${where}.` }[status] ?? "Removal";
  return [
    el("h1", {}, title),
    el("p", { class: "lead" }, status === "failed"
      ? "Fix the cause that the log names, then remove again. Each step checks before it reports."
      : "Each step checks that its part is gone before the next one starts."),
    jobSteps(view.job),
    signInAgainBlock(),
    plansBlock(view.job),
    jobBlock(),
    notice(),
    status === "failed" ? buttons(button("Remove again", "danger", async () => {
      form.confirm = view.state.env;
      form.gcpConfirm = view.state.env;
      await (targetOf() === "gcp" ? startGcpRemove() : startRemove());
    }, jobRunning())) : null,
    status === "done" ? buttons(button("Back to the start", "secondary", () => go("target"))) : null,
  ];
}

// removeBack is the step that Back on the confirmation of a removal leads to.
let removeBack = "done";

function drawRemoveConfirm() {
  const state = view.state;
  return [
    el("h1", {}, "Remove S.R.C. from your AWS account."),
    el("p", { class: "lead" }, `The control plane ${state.env} in the account ${state.account} goes away, with its ` +
      "dashboard. Its history goes too, unless you keep a final snapshot of the database. You cannot undo it."),
    notice(),
    removeBlock(null, button("Back", "secondary", () => {
      const back = removeBack;
      removeBack = "done";
      go(back);
    })),
  ];
}

// ---------------------------------------------------------------- 10. hand over

function drawHandover() {
  const up = view.dashboard_up;
  return [
    el("h1", {}, up ? "The control plane runs. It is yours now." : "The control plane does not answer here."),
    el("p", { class: "lead" }, "On a first run it plans the first deployment of the example application " +
      "and waits. Nothing is created until the approvers agree. The wizard does not approve for you."),
    modelFact(),
    view.job && view.job.name !== "deploy" ? jobBlock() : null,
    notice(),
    buttons(
      up ? el("a", { href: `${view.dashboard_url}/approvals`, target: "_blank", rel: "noopener" },
        button("Open the first approval", "primary", () => {})) : null,
      up ? null : button("Start the control plane", "primary", startDeploy, jobRunning())),
    view.in_app ? appHelp() : el("p", { class: "help" }, "To stop, press Ctrl+C in the terminal. To start again later, run ",
      el("code", {}, "clanker up"), ". To remove the local environment and its history, run ", el("code", {}, "clanker reset"), "."),
  ];
}

function appHelp() {
  return el("p", { class: "help" }, "To stop the control plane, quit this app. To start it again, open the app: " +
    "it starts the control plane and shows the dashboard. To remove the local environment and start again, " +
    "choose Reset Demo Environment in the S.R.C. menu.");
}

// In the app, a setup that is finished starts the control plane and shows the dashboard.
async function resume() {
  const showDashboard = () => window.location.assign(view.dashboard_url);
  if (view.dashboard_up) {
    showDashboard();
    return;
  }
  try {
    await call("POST", "/api/deploy");
    await refresh();
    go("create");
    watchJob(showDashboard);
  } catch (error) {
    draw();
    fail(error);
  }
}

const DRAW = { target: drawTarget, checks: drawChecks, key: drawKey, signin: drawSignIn, "gcp-signin": drawGcpSignIn,
  project: drawProject, survey: drawSurvey, "gcp-place": drawGcpPlace, "gcp-done": drawGcpDone,
  where: drawWhere,
  details: drawDetails, review: drawReview, create: drawCreate, handover: drawHandover, done: drawDone,
  remove: drawRemove };

// signInLostBlock asks for a new sign-in after a new start of the wizard: it keeps a
// sign-in with IAM Identity Center or with keys in memory only. The page of the control plane
// needs no sign-in, so it does not ask there: Change or upgrade… and Remove… ask.
function signInLostBlock() {
  if (targetOf() !== "aws" || !view?.state.account || view.signed_in ||
    ["target", "checks", "signin", "done"].includes(step)) {
    return null;
  }
  return el("div", { class: "notice notice-warning", role: "alert" },
    el("strong", {}, "Sign in to AWS again. "),
    "The wizard keeps a sign-in with IAM Identity Center or with keys in memory only, so it ended when the wizard " +
      "stopped. The choices of the other steps stay when you sign in to the same account.",
    buttons(button("Sign in", "primary", () => go("signin"))));
}

function draw() {
  drawSteps();
  main.replaceChildren(...[signInLostBlock(), ...DRAW[step]()].flat().filter(Boolean));
  // A log shows its last lines.
  for (const log of main.querySelectorAll("div.log")) log.scrollTop = log.scrollHeight;
}

// showRelease shows one line under the header when a newer release of S.R.C. is out than
// this program, on every step. In the app, the app installs it; in a terminal, the person
// downloads it. A check that fails shows nothing.
async function showRelease() {
  let answer;
  try {
    answer = await call("GET", "/api/release");
  } catch {
    return;
  }
  const newer = answer.notice;
  if (!newer) return;
  const link = (text) => el("a", { href: newer.url, target: "_blank", rel: "noopener" }, text);
  const line = document.getElementById("release-notice");
  line.replaceChildren(`S.R.C. ${newer.latest} is out. You run ${newer.running}. `,
    ...(view?.in_app
      ? ["To update, choose Check for Updates… in the S.R.C. menu. ", link("Release notes")]
      : [link("Release notes and downloads")]));
  line.hidden = false;
}

async function start() {
  if (token === "") {
    main.replaceChildren(el("div", { class: "notice notice-error" },
      "This page needs the address that ", el("code", {}, "clanker setup"), " printed. It contains an access token."));
    return;
  }
  try {
    await refresh();
  } catch (error) {
    main.replaceChildren(el("div", { class: "notice notice-error" }, error.message));
    return;
  }
  showRelease();
  form.target = view.state.target;
  form.env = view.state.env || form.env;
  form.operator = view.state.operator || form.operator;
  const exists = view.state.deployed || view.state.installed;
  form.t3Approvers = view.state.t3_approvers || (exists ? 0 : form.t3Approvers);
  form.packs = view.state.packs || (view.packs?.length ? [view.packs[0].name] : []);
  if (view.state.deployed && view.state.target === "local" && !view.state.key_choice) {
    // The saved choice is one that this version does not have.
    step = "key";
    message = { kind: "error", text: "Choose a language model. S.R.C. needs one to start " +
      "the control plane." };
  } else if (view.state.deployed && view.state.target === "local") {
    step = "handover";
    if (view.in_app && !jobRunning()) {
      await resume();
      return;
    }
  }
  if (view.state.target === "aws" && view.state.installed) step = "done";
  if (view.state.target === "gcp" && view.state.gcp_result) step = "gcp-done";
  // A Create that failed shows its log; one that ended goes to Done.
  if (view.job?.name === "install" && view.job.status === "failed") step = "create";
  if (view.job?.name === "remove") step = "remove";
  if (jobRunning()) {
    step = { deploy: "create", model: "key", install: "create", remove: "remove" }[view.job.name] ?? step;
    watchJob(view.job.name === "install" ? showControlPlane : undefined);
  }
  // A sign-in on the portal that waits for its approval goes on after a reload.
  if (view.portal?.status === "waiting") watchPortal();
  if (view.gcp?.status === "waiting") watchGcp();
  draw();
}

start();
