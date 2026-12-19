#!/usr/bin/env node
// solid-glass-imports.mjs — the one door to the vendored Solid Glass layer.
//
// `third_party/nsh-solid-glass` is a git submodule at the repo root, pinned to
// a public tag (see INTEGRATION.md §2). Its public entry is `src/sg/index.ts`,
// and `apps/fde2e-desk/src/ui/solid-glass.ts` is the consumer's only barrel.
// Three rules:
//
//   1. Only that barrel may import `third_party/nsh-solid-glass/src/sg/**`,
//      and it must export the public index exactly (not `src/sg/ui`, a demo
//      file or an absolute path).
//   2. Consumer files must not import `nsh/base` directly: controls come from
//      the Solid Glass barrel, not a second hand-styled layer.
//   3. Consumer files must not carry the old shadcn/emerald/amber style tokens
//      or literal colours. Surfaces come from SG materials and theme tokens.
//
// Usage (cwd-independent):
//   node <repo>/scripts/solid-glass-imports.mjs --app apps/fde2e-desk
//   node <repo>/scripts/solid-glass-imports.mjs --self-test
//   node <repo>/scripts/solid-glass-imports.mjs --self-test --app apps/fde2e-desk
//
// Exit codes: 0 clean, 1 violations (or a failed --self-test), 2 usage/setup.
// Violations are `path:line reason` on stdout, one per line.
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import process from "node:process";
import { fileURLToPath } from "node:url";

const HERE = path.dirname(fileURLToPath(import.meta.url));
const ROOT = path.resolve(HERE, "..");
const DEFAULT_APP = path.join(ROOT, "apps", "fde2e-desk");

const BARREL = path.join("src", "ui", "solid-glass.ts");
const BARREL_SPECIFIER = "../../../../third_party/nsh-solid-glass/src/sg/index";
const VENDOR_SG = "third_party/nsh-solid-glass/src/sg";

/** Static import, side-effect import, dynamic import and require, as the
 * specifier text only. `export … from` is covered by `from`. */
const SPECIFIER = /\b(?:from\s*|import\s*\(\s*|require\s*\(\s*|import\s+)["']([^"']+)["']/g;

/** The old local style vocabulary: shadcn colour utilities, rounding utilities
 * and literal colours. Comments are stripped before this runs. */
const LEGACY_STYLE = [
  /\b(?:bg|text|border|ring|fill|stroke|from|to|via|shadow)-(?:emerald|amber|primary|card|muted|foreground|background|border|popover|secondary|accent|destructive|input|ring)\b(?:-\d+)?/g,
  /\brounded-(?:none|sm|md|lg|xl|2xl|3xl|full)\b/g,
  /#[0-9a-fA-F]{3,8}\b/g,
  /\b(?:oklch|rgba?|hsla?)\(/g,
];

const SKIP_DIRS = new Set([".nsh", "node_modules", "dist", ".git", "vendor", "third_party"]);

function walk(dir, files = []) {
  let entries;
  try {
    entries = fs.readdirSync(dir, { withFileTypes: true });
  } catch {
    return files;
  }
  for (const entry of entries) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      if (!SKIP_DIRS.has(entry.name) && !entry.name.startsWith(".")) walk(full, files);
    } else if (/\.(ts|tsx)$/.test(entry.name)) {
      files.push(full);
    }
  }
  return files;
}

/** Blank block comments and strip `//` tails while keeping line numbers. */
function stripComments(source) {
  let out = "";
  let quote = null;
  let i = 0;
  while (i < source.length) {
    const ch = source[i];
    if (quote) {
      out += ch;
      if (ch === "\\") {
        out += source[i + 1] ?? "";
        i += 2;
        continue;
      }
      if (ch === quote) quote = null;
      i++;
      continue;
    }
    if (ch === '"' || ch === "'" || ch === "`") {
      quote = ch;
      out += ch;
      i++;
      continue;
    }
    if (ch === "/" && source[i + 1] === "*") {
      i += 2;
      while (i < source.length && !(source[i] === "*" && source[i + 1] === "/")) {
        out += source[i] === "\n" ? "\n" : " ";
        i++;
      }
      if (i < source.length) i += 2;
      continue;
    }
    if (ch === "/" && source[i + 1] === "/") {
      while (i < source.length && source[i] !== "\n") i++;
      continue;
    }
    out += ch;
    i++;
  }
  return out;
}

/** Whether a specifier reaches the vendored public layer, however it is spelled
 * (`../../../../third_party/…`, `vendor/…`, `/abs/…`). */
function reachesVendorSg(specifier) {
  return specifier.split("?")[0].replaceAll("\\", "/").includes(VENDOR_SG);
}

function specifiersOf(source) {
  const found = [];
  const lines = source.split("\n");
  for (let index = 0; index < lines.length; index++) {
    for (const match of lines[index].matchAll(SPECIFIER)) {
      found.push({ specifier: match[1], line: index + 1 });
    }
  }
  return found;
}

/** The violations for one app root. `displayRoot` is what the caller prints. */
function scan(appDir) {
  const srcRoot = path.join(appDir, "src");
  if (!fs.existsSync(srcRoot)) throw new Error(`no src directory at ${srcRoot} (pass --app <dir>)`);
  const files = walk(srcRoot);
  const appEntry = path.join(appDir, "App.tsx");
  if (fs.existsSync(appEntry)) files.push(appEntry);
  const appName = path.basename(appDir);
  const displayRoot = path.join(appName, "src");
  const violations = [];

  const barrelPath = path.join(appDir, BARREL);
  if (!fs.existsSync(barrelPath)) {
    violations.push({ file: `${appName}/src/ui/solid-glass.ts`, line: 1, reason: "the Solid Glass barrel is missing" });
  }

  for (const file of files) {
    const relative = path.relative(srcRoot, file);
    const display = relative.startsWith("..")
      ? `${appName}/App.tsx`
      : `${displayRoot}/${relative}`.replaceAll("\\", "/");
    const isBarrel = path.resolve(file) === path.resolve(barrelPath);
    const source = stripComments(fs.readFileSync(file, "utf8"));

    for (const { specifier, line } of specifiersOf(source)) {
      if (reachesVendorSg(specifier)) {
        if (!isBarrel) {
          violations.push({
            file: display,
            line,
            reason: `imports "${specifier}" — the vendored Solid Glass layer is reachable only through ${path.join(appName, BARREL)}`,
          });
        } else if (specifier !== BARREL_SPECIFIER) {
          violations.push({
            file: display,
            line,
            reason: `the barrel must export "${BARREL_SPECIFIER}" (the public src/sg/index), not "${specifier}"`,
          });
        }
        continue;
      }
      if (isBarrel) continue;
      if (specifier === "nsh/base" || specifier.startsWith("nsh/base/")) {
        violations.push({
          file: display,
          line,
          reason: `imports "${specifier}" directly — controls must come from ${path.join(appName, BARREL)}`,
        });
      }
    }

    if (isBarrel) continue;
    const lines = source.split("\n");
    for (let index = 0; index < lines.length; index++) {
      for (const pattern of LEGACY_STYLE) {
        pattern.lastIndex = 0;
        const match = pattern.exec(lines[index]);
        if (match !== null) {
          violations.push({
            file: display,
            line: index + 1,
            reason: `legacy local style "${match[0]}" — use Solid Glass materials/tones, not hand-picked colours or radii`,
          });
          break;
        }
      }
    }
  }
  return violations;
}

// ---------------------------------------------------------------------------
// --self-test: the negative control. A clean fixture passes; a second vendor
// door, a drifted barrel, a direct nsh/base import and legacy style tokens are
// all rejected; removing the bad files restores a clean scan.

function runSelfTest() {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "solid-glass-imports-"));
  const app = path.join(dir, "apps", "fde2e-desk");
  const ui = path.join(app, "src", "ui");
  const screens = path.join(app, "src", "screens");
  fs.mkdirSync(ui, { recursive: true });
  fs.mkdirSync(screens, { recursive: true });
  const write = (file, text) => fs.writeFileSync(file, `${text}\n`);
  const writeBarrel = (specifier) => write(path.join(ui, "solid-glass.ts"), `export * from "${specifier}";`);

  write(path.join(app, "App.tsx"), 'import { Button } from "./src/ui/solid-glass";\nexport const ok = Button;');
  writeBarrel(BARREL_SPECIFIER);
  write(path.join(ui, "good.ts"), 'import { Badge } from "./solid-glass";\nexport const ok = Badge;');
  write(path.join(screens, "comment.ts"), '// legacy bg-emerald-950 #ff0000 rounded-xl is only prose\nexport const ok = 1;');

  const problems = [];
  const clean = scan(app);
  if (clean.length > 0) problems.push(`the clean fixture reports ${clean.length} violation(s): ${JSON.stringify(clean)}`);

  write(path.join(screens, "bad.tsx"), 'import { Btn } from "../../../third_party/nsh-solid-glass/src/sg/ui";\nexport const bad = Btn;');
  write(path.join(screens, "bad-dynamic.ts"), 'export const load = () => import("../../../third_party/nsh-solid-glass/src/sg/materials");');
  write(path.join(screens, "bad-base.tsx"), 'import { Button as BaseButton } from "nsh/base";\nexport const bad = BaseButton;');
  write(path.join(screens, "bad-style.tsx"), 'export const bad = <View class="bg-amber-950 text-emerald-300 rounded-xl" />;');
  write(path.join(screens, "bad-hex.ts"), 'export const bad = { color: "#12ab34" };');
  const bad = scan(app);
  if (bad.length !== 5) problems.push(`the violating fixture produced ${bad.length} violation(s), want 5`);
  if (!bad.every((violation) => violation.file.includes("fde2e-desk/src/screens/") && violation.line > 0)) {
    problems.push("violations lack a fde2e-desk/src/screens path or a line number");
  }
  for (const file of ["bad.tsx", "bad-dynamic.ts", "bad-base.tsx", "bad-style.tsx", "bad-hex.ts"]) {
    fs.rmSync(path.join(screens, file));
  }
  const cleanAgain = scan(app);
  if (cleanAgain.length > 0) problems.push(`the clean twin still reports ${cleanAgain.length} violation(s)`);

  writeBarrel("../../../third_party/nsh-solid-glass/src/sg/ui");
  const drifted = scan(app);
  if (drifted.length === 0) problems.push("a barrel exporting src/sg/ui instead of src/sg/index produced no violation");
  writeBarrel(BARREL_SPECIFIER);

  fs.rmSync(dir, { recursive: true, force: true });

  if (problems.length > 0) {
    console.error("solid-glass-imports: self-test FAIL");
    for (const problem of problems) console.error(`  ${problem}`);
    return 1;
  }
  console.log("solid-glass-imports: self-test PASS — a second vendor door, a drifted barrel, nsh/base and legacy style tokens are rejected; the barrel and its consumers pass");
  return 0;
}

// ---------------------------------------------------------------------------

function parseArgs(argv) {
  const args = { app: DEFAULT_APP, appExplicit: false, selfTest: false };
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === "--app") {
      const next = argv[++i];
      if (!next) throw new Error("--app needs a directory");
      args.app = path.resolve(next);
      args.appExplicit = true;
    } else if (arg === "--self-test") args.selfTest = true;
    else if (arg === "--help" || arg === "-h") args.help = true;
    else throw new Error(`unknown argument: ${arg}`);
  }
  return args;
}

function main() {
  let args;
  try {
    args = parseArgs(process.argv.slice(2));
  } catch (error) {
    console.error(`solid-glass-imports: ${error.message}`);
    return 2;
  }
  if (args.help) {
    console.log("usage: node scripts/solid-glass-imports.mjs [--app <dir>] [--self-test]");
    return 0;
  }

  let failed = 0;
  if (args.selfTest) failed = runSelfTest() || failed;
  if (args.selfTest && !args.appExplicit) return failed;

  let violations;
  try {
    violations = scan(args.app);
  } catch (error) {
    console.error(`solid-glass-imports: ${error.message}`);
    return 2;
  }
  for (const violation of violations) console.log(`${violation.file}:${violation.line} ${violation.reason}`);
  if (violations.length > 0) {
    console.log(`solid-glass-imports: ${violations.length} violation(s) — the vendored Solid Glass layer has one door: apps/<app>/src/ui/solid-glass.ts`);
    return 1;
  }
  console.log(`solid-glass-imports: clean — only src/ui/solid-glass.ts imports ${VENDOR_SG}/**, it exports the public index, and no consumer uses nsh/base or legacy local styles`);
  return failed;
}

process.exit(main());
