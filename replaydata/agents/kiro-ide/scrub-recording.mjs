// scrub-recording.mjs — make a staged Kiro IDE recording fit to publish (#2192).
//
//   KIRO_HOME=<store> node scrub-recording.mjs <staged-cell-dir> <workspace>
//       cleans the files in place. run-cell.sh calls it right after curation,
//       so the recording that is replayed and graded is the one that is
//       committed. The raw one stays in staging, inside the run's KIRO_HOME.
//   node scrub-recording.mjs --check <recording-dir>
//       changes nothing; reports what a cleaned recording must not hold.
//
// Exit 0 clean, 1 refused with the reasons on stderr.
//
// WHAT GOES. Kiro's store holds more than a turn: its system prompt
// (session_start), a session context (agent_note), what a tool gave back
// (tool_result: any file's contents), the request ids of the account's calls, and
// host paths with the user's name. The run's own store and
// workspace get fixed names; any other path of the host is refused. The replay
// reads one of them, the workspace, as the session's directory, and a fixed name
// does for that.
//
// KNOWN FIELDS ONLY. Every field of every row type is listed below, and every
// field of session.json (transcript.json in a recording), to keep or to replace.
// A type or field that is not listed is refused, not passed on and not blanked:
// a new Kiro version has to be looked at once.
//
// SAME LENGTH. The daemon's events carry the transcript's size at each look,
// and the replay cuts the file at those sizes. So a cleaned row is filled up
// with spaces to its old byte length, which JSON allows. session.json has no
// recorded size and is simply written again.

import { readFileSync, readdirSync, realpathSync, writeFileSync } from "node:fs";
import { hostname, userInfo } from "node:os";
import { join } from "node:path";

const KEEP = true;
// A pattern keeps what it matches and refuses the rest. No id, path or address
// is made of these alone.
const PLAIN_WORDS = /^[A-Za-z ,.']*$/;
const ZERO_TRACE = `00-${"0".repeat(32)}-${"0".repeat(16)}-00`;
const ZERO_UUID = "00000000-0000-0000-0000-000000000000";

const COMMON = {
  id: KEEP, timestamp: KEEP, "payload.type": KEEP,
  "payload.executionId": KEEP, "payload.turnId": KEEP,
};
const ROWS = {
  agent_note: { "payload.content": "[session context removed]" },
  // The lists named here have only been seen empty. An entry in one is refused.
  user: {
    "payload.content": KEEP, "payload.documents": KEEP, "payload.images": KEEP,
    "payload._meta.traceparent": ZERO_TRACE,
    "payload._meta.kiro.userMessageTag": KEEP,
    "payload._meta.kiro.peerPromptGeneration": KEEP,
  },
  turn_start: { "payload.boundarySource": KEEP, "payload.userMessageTag": KEEP },
  session_metadata: {
    "payload.key": KEEP,
    "payload.value.main": KEEP, "payload.value.delegated": KEEP, "payload.value.auxiliary": KEEP,
    "payload.value.usagePercentage": KEEP,
    // key displayError: what the chat shows when a turn fails.
    "payload.value.message": PLAIN_WORDS, "payload.value.errorType": KEEP, "payload.value.retryErrorType": KEEP,
  },
  // Another tool than read_file has to be looked at first, with its arguments.
  // What a tool gave back is never kept.
  tool_call: {
    "payload.toolCallId": KEEP, "payload.toolName": /^read_file$/, "payload.args.path": KEEP,
    "payload.status": KEEP, "payload.title": KEEP, "payload.responseMessageId": KEEP,
    "payload._meta.kiro.agentMode": KEEP, "payload._meta.kiro.toolOrigin": KEEP,
  },
  tool_result: {
    "payload.toolCallId": KEEP, "payload.content": "[tool output removed]",
    "payload.success": KEEP, "payload.status": KEEP, "payload.title": KEEP,
    "payload.kind": KEEP, "payload.actionType": KEEP,
    "payload._meta.kiro.agentMode": KEEP, "payload._meta.kiro.toolOrigin": KEEP,
  },
  assistant: {
    "payload.content": KEEP,
    "payload.operationType": KEEP,
    "payload._meta.kiro.agentMode": KEEP,
  },
  usage_summary: {
    "payload.promptTurnSummaries": KEEP, // an empty list, of a turn that failed
    "payload.promptTurnSummaries[].unit": KEEP,
    "payload.promptTurnSummaries[].unitPlural": KEEP,
    "payload.promptTurnSummaries[].usage": KEEP,
    "payload.promptTurnSummaries[].usedTools[]": KEEP,
    "payload.status": KEEP, "payload.elapsedTime": KEEP,
    "payload.requestIds[]": ZERO_UUID,
  },
  session_event: {
    "payload.category": KEEP, "payload.context.status": KEEP,
    "payload.context.executionId": KEEP, "payload.context.turnId": KEEP,
  },
  turn_end: { "payload.boundarySource": KEEP, "payload.stopReason": KEEP },
  session_start: {
    "payload.agentType": KEEP,
    "payload.content": "[vendor system prompt removed]",
    "payload.messageId": KEEP, "payload.forcedRole": KEEP,
    "payload.composition.schema": KEEP, "payload.composition.contentChars": KEEP,
    "payload.composition.steeringFiles": KEEP,
  },
};

const SESSION = {
  schemaVersion: KEEP, dataModelVersion: KEEP, id: KEEP, title: KEEP, status: KEEP,
  createdAt: KEEP, lastModifiedAt: KEEP,
  "workspacePaths[]": "/workspace", "rootPaths[]": "/workspace",
  modelId: KEEP, "modelNamedBy.modelId": KEEP, "modelNamedBy.by": KEEP,
  "contextSnapshotModelDisplay.modelId": KEEP, "contextSnapshotModelDisplay.display": KEEP,
  "skillCatalogueContextWindow.modelId": KEEP, "skillCatalogueContextWindow.tokens": KEEP,
  agentMode: KEEP, autopilot: KEEP, workflowLaunch: KEEP, workflowsEnabled: KEEP,
  semanticReviewEnabled: KEEP, codeReviewEnabled: KEEP, ftaEnabled: KEEP,
  specPlanEnabled: KEEP, specWorkflow: KEEP, specSkipClarificationEnabled: KEEP,
  disableAutoCompaction: KEEP,
  "memoryConfig.mode": KEEP, "memoryConfig.reflection": KEEP,
  memoryConfigSource: KEEP, memoryToolProfile: KEEP,
  "_meta.kiro.policyPreset[]": KEEP, "_meta.kiro.shellType": KEEP,
  "_meta.kiro.settings.compaction.enabled": KEEP,
  "_meta.kiro.settings.compaction.autoCompactionThreshold": KEEP,
  "_meta.kiro.settings.codeReview.enabled": KEEP,
  "_meta.kiro.settings.goal.enabled": KEEP,
  "_meta.kiro.settings.workflows.enabled": KEEP,
};

const HOST_TRACES = [
  ["a home directory", /\/(?:Users|home)\/[^/"\s]+/],
  ["a temp directory of the host", /\/(?:private|tmp|var\/folders)\//],
  ["a mail address", /(?<![\w.+-])[\w.+-]+@[\w-]+\.[a-z]{2,}/i],
  ["an AWS account or profile id", /\barn:aws/],
];

// cleanFields replaces the listed fields of a parsed document and returns the
// names of the fields nobody has looked at yet.
function cleanFields(doc, known, where) {
  const unknown = [];
  const walk = (node, path) => {
    for (const key of Object.keys(node)) {
      const name = path ? `${path}.${key}` : key;
      const at = Array.isArray(node) ? `${path}[]` : name;
      const value = node[key];
      // An empty list or object has no field to look at, so its own name is judged.
      const nested = value !== null && typeof value === "object" && Object.keys(value).length > 0;
      if (nested) walk(value, at);
      else if (!Object.hasOwn(known, at)) unknown.push(`field ${at} of ${where}`);
      else if (known[at] instanceof RegExp) {
        if (!known[at].test(value)) unknown.push(`value "${value}" of ${at} of ${where}`);
      } else if (known[at] !== KEEP) node[key] = known[at];
    }
  };
  walk(doc, "");
  return unknown.map(notListed);
}

const notListed = (what) => `${what} is not in scrub-recording.mjs: look at it, then list it`;

function cleanRow(row) {
  const type = row?.payload?.type;
  if (!Object.hasOwn(ROWS, type)) return [notListed(`row type "${type}"`)];
  return cleanFields(row, { ...COMMON, ...ROWS[type] }, `a ${type} row`);
}

function cleanTranscript(before, replacePaths) {
  const problems = new Set();
  const lines = before.split("\n").map((line, i) => {
    if (line === "") return line;
    let row;
    try {
      row = JSON.parse(line);
    } catch {
      problems.add(`transcript line ${i + 1} is not JSON`);
      return line;
    }
    cleanRow(row).forEach((p) => problems.add(p));
    const clean = replacePaths(JSON.stringify(row));
    const spare = Buffer.byteLength(line) - Buffer.byteLength(clean);
    if (spare < 0) problems.add(`transcript line ${i + 1} grew by ${-spare} bytes, so the recorded sizes would no longer fit`);
    return clean + " ".repeat(Math.max(spare, 0));
  });
  return { after: lines.join("\n"), problems };
}

function cleanSession(before, replacePaths) {
  let doc;
  try {
    doc = JSON.parse(before);
  } catch {
    doc = null;
  }
  if (doc === null || typeof doc !== "object" || Array.isArray(doc)) return { after: before, problems: ["session.json is no JSON object"] };
  const problems = cleanFields(doc, SESSION, "session.json");
  return { after: `${replacePaths(JSON.stringify(doc, null, 2))}\n`, problems };
}

// CLEANERS has the files of the recording that Kiro wrote. Every other one is
// the daemon's or the rig's.
const CLEANERS = { "transcript.jsonl": cleanTranscript, "transcript.json": cleanSession };
const onlyPaths = (before, replacePaths) => ({ after: replacePaths(before), problems: [] });
const cleanFile = (name, before, replacePaths) => (CLEANERS[name] ?? onlyPaths)(before, replacePaths);

// holdsWord finds a name that stands on its own, dots in it included: "ingo" in
// "by ingo." but not in "ingots".
function holdsWord(text, word) {
  const literal = word.replace(/[.*+?^${}()|[\]\\]/g, String.raw`\$&`);
  return new RegExp(String.raw`(?<![\p{L}\p{N}_-])${literal}(?![\p{L}\p{N}_-])`, "u").test(text);
}

const recordingFiles = (dir) => readdirSync(dir).filter((n) => /\.(jsonl|json|golden)$/.test(n));

function hostTraces(name, text) {
  return HOST_TRACES.flatMap(([what, re]) => {
    const hit = re.exec(text);
    return hit ? [`${name} holds ${what}: ${hit[0]}`] : [];
  });
}

function check(dir) {
  const files = recordingFiles(dir);
  if (!files.includes("transcript.jsonl")) return [`${dir} has no transcript.jsonl: nothing was checked`];
  return files.flatMap((name) => {
    const text = readFileSync(join(dir, name), "utf8");
    const { after, problems } = cleanFile(name, text, (s) => s);
    const left = after === text ? [] : [`${name} still holds text that is to be removed`];
    return [...hostTraces(name, text), ...problems, ...left];
  });
}

// pathReplacer maps the run's own directories to fixed names, longest first.
function pathReplacer(workspace) {
  const real = (p) => {
    try { return realpathSync(p); } catch { return p; }
  };
  const pairs = [[process.env.KIRO_HOME, "/kiro-home"], [workspace, "/workspace"]]
    .flatMap(([from, to]) => [[from, to], [real(from), to]])
    .sort((a, b) => b[0].length - a[0].length);
  return (text) => pairs.reduce((t, [from, to]) => t.replaceAll(from, to), text);
}

function scrub(dir, workspace) {
  const replacePaths = pathReplacer(workspace);
  const files = recordingFiles(dir);
  if (!files.includes("transcript.jsonl")) return [`${dir} has no transcript.jsonl: nothing to clean`];
  const problems = [];
  const cleaned = [];
  const personal = [["user name", userInfo().username], ["host name", hostname().replace(/\.local$/, "")]];
  for (const name of files) {
    const before = readFileSync(join(dir, name), "utf8");
    const { after, problems: found } = cleanFile(name, before, replacePaths);
    problems.push(...found, ...hostTraces(name, after));
    for (const [what, word] of personal) {
      if (holdsWord(after, word)) problems.push(`${name} still holds the ${what}`);
    }
    cleaned.push([join(dir, name), after]);
  }
  if (problems.length === 0) cleaned.forEach(([path, text]) => writeFileSync(path, text));
  return problems;
}

const args = process.argv.slice(2);
const checking = args[0] === "--check";
if (args.length !== 2 || (!checking && !process.env.KIRO_HOME)) {
  console.error("usage: KIRO_HOME=<store> node scrub-recording.mjs <staged-cell-dir> <workspace>\n       node scrub-recording.mjs --check <recording-dir>");
  process.exit(2);
}
const problems = checking ? check(args[1]) : scrub(args[0], args[1]);
problems.forEach((p) => console.error(`scrub-recording: ${p}`));
process.exit(problems.length ? 1 : 0);
