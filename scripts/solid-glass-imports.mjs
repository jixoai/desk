#!/usr/bin/env node
// solid-glass-imports.mjs — the one door to the vendored Solid Glass layer.
//
// `third_party/nsh-solid-glass` is a git submodule at the repo root, pinned to
// a public tag (see INTEGRATION.md §2). Its public entry is `src/sg/index.ts`,
// and `apps/fde2e-desk/src/ui/solid-glass.ts` is the consumer's only barrel.
// Three rules:
//
//   1. Only that barrel may reach `third_party/nsh-solid-glass/src/sg/**`.
//      Specifiers are tokenized (not line-matched), JS-unescaped and resolved,
//      so `./`, `../`, `\uXXXX`, query strings, backticks, template
//      interpolations and dynamic imports cannot make a second door. The
//      barrel itself must be exactly one `export * from` of the public index:
//      no extra `nsh/base` or demo export.
//   2. Consumer files must not import `nsh/base` directly: controls come from
//      the Solid Glass barrel, not a second hand-styled layer. Indirect
//      loaders (`createRequire`, `require.resolve`, aliased `require`) and
//      dynamic/template specifiers are rejected too.
//   3. Consumer files must not carry old shadcn/Tailwind colour utilities
//      (named, or arbitrary colour/shadow values), rounding utilities or
//      literal colours. Arbitrary non-colour sizes such as `text-[13px]` are
//      allowed. Surfaces come from SG materials and theme tokens.
//
// All `src/**` code files are scanned, including hidden dirs and any
// `vendor`/`third_party` subdirectory (only build/cache dirs are skipped),
// plus `App.*` entries including `App.ts`.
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
const DEFAULT_VENDOR_SG_ABS = path.resolve(ROOT, VENDOR_SG);
const CODE_FILE = /\.(?:ts|tsx|mts|cts|js|jsx|mjs|cjs)$/;
const APP_ENTRIES = ["App.tsx", "App.ts", "App.jsx", "App.js", "App.mjs", "App.cjs", "App.mts", "App.cts"];

const COLOR =
  "black|white|slate|gray|zinc|neutral|stone|red|orange|amber|yellow|lime|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|fuchsia|pink|rose|primary|secondary|muted|foreground|background|card|popover|border|input|ring|destructive|accent|success|warning|info";

// Arbitrary colour/shadow utilities, not arbitrary sizes: `text-[13px]` is
// allowed while `bg-[red]`, `text-[#fff]`, `bg-[rgb(...)]`,
// `border-[1px_solid_red]`, `bg-[linear-gradient(red,blue)]` and
// `shadow-[0_0_2px_black]` are rejected. The lookahead checks the bracketed
// value for colour tokens (hex, colour function/var, named colour boundary).
const ARBITRARY_COLOUR = new RegExp(
  `\\b(?:bg|text|border|ring|fill|stroke|from|to|via|outline|decoration|divide|placeholder|caret|accent)-\\[(?=[^\\]]*(?:#[0-9a-fA-F]{3,8}(?![0-9a-fA-F])|(?:rgba?|hsla?|oklch|oklab|lab|lch|color-mix|color|hwb)\\(|var\\(--|(?:${COLOR})(?=[^a-z0-9._-]|\\])|[^\\]]*[^a-z0-9._-](?:${COLOR})(?=[^a-z0-9._-]|\\])))[^\\]]*\\]`,
  "g",
);

/** The old local style vocabulary. Comments are stripped first. */
const LEGACY_STYLE = [
  new RegExp(
    `\\b(?:bg|text|border|ring|fill|stroke|from|to|via|shadow|outline|decoration|divide|placeholder|caret|accent)-(?:${COLOR})(?:-\\d+)?\\b`,
    "g",
  ),
  ARBITRARY_COLOUR,
  /\bshadow-\[[^\]]+\]/g,
  /\brounded-(?:none|sm|md|lg|xl|2xl|3xl|full)\b/g,
  /\brounded-\[[^\]]+\]/g,
  /#[0-9a-fA-F]{3,8}\b/g,
  /\b(?:oklch|rgba?|hsla?)\(/g,
];

// `vendor`/`third_party` and hidden dirs under src are intentionally scanned:
// hiding a second copy of SG there must not bypass the one-door rule. Only
// build/cache dirs are skipped.
const SKIP_DIRS = new Set([".nsh", "node_modules", "dist", ".git"]);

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
      if (!SKIP_DIRS.has(entry.name)) walk(full, files);
    } else if (CODE_FILE.test(entry.name)) {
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

/**
 * Decode JS string-literal escapes (e.g. `\u0073g`, `\x73`) so a specifier is
 * resolved with its runtime value rather than its source spelling.
 */
function decodeStringEscapes(raw) {
  let out = "";
  for (let i = 0; i < raw.length; i++) {
    const ch = raw[i];
    if (ch !== "\\") {
      out += ch;
      continue;
    }
    const next = raw[++i];
    if (next === undefined) {
      out += "\\";
      break;
    }
    if (next === "u") {
      if (raw[i + 1] === "{") {
        const end = raw.indexOf("}", i + 2);
        const hex = end === -1 ? "" : raw.slice(i + 2, end);
        if (/^[0-9a-fA-F]{1,6}$/.test(hex)) {
          out += String.fromCodePoint(parseInt(hex, 16));
          i = end;
          continue;
        }
      } else {
        const hex = raw.slice(i + 1, i + 5);
        if (/^[0-9a-fA-F]{4}$/.test(hex)) {
          out += String.fromCharCode(parseInt(hex, 16));
          i += 4;
          continue;
        }
      }
      out += "u";
      continue;
    }
    if (next === "x") {
      const hex = raw.slice(i + 1, i + 3);
      if (/^[0-9a-fA-F]{2}$/.test(hex)) {
        out += String.fromCharCode(parseInt(hex, 16));
        i += 2;
        continue;
      }
      out += "x";
      continue;
    }
    if (next === "\n") continue;
    if (next === "\r") {
      if (raw[i + 1] === "\n") i++;
      continue;
    }
    const simple = { n: "\n", r: "\r", t: "\t", b: "\b", f: "\f", v: "\v", 0: "\0" };
    if (Object.prototype.hasOwnProperty.call(simple, next)) {
      out += simple[next];
      continue;
    }
    out += next;
  }
  return out;
}

/**
 * A small JS/TSX tokenizer: enough to read module specifiers across lines and
 * past comments, strings, template literals and JSX text. It does not build an
 * AST; the scanner only needs `import`/`export`/`require` forms and strings.
 * Template `${...}` expressions are tokenized too so loaders cannot hide in
 * template text.
 */
function tokenize(source) {
  const length = source.length;
  let index = 0;
  let line = 1;
  let column = 1;

  const advance = (count = 1) => {
    for (let step = 0; step < count && index < length; step++) {
      const ch = source[index++];
      if (ch === "\n") {
        line += 1;
        column = 1;
      } else {
        column += 1;
      }
    }
  };

  const skipLine = () => {
    while (index < length && source[index] !== "\n") advance();
  };

  const skipBlock = () => {
    advance(2);
    while (index < length && !(source[index] === "*" && source[index + 1] === "/")) advance();
    if (index < length) advance(2);
  };

  const readString = (quote) => {
    const startLine = line;
    const startColumn = column;
    advance();
    let raw = "";
    while (index < length) {
      const ch = source[index];
      if (ch === "\\") {
        raw += ch;
        advance();
        if (index < length) {
          raw += source[index];
          advance();
        }
        continue;
      }
      if (ch === quote) {
        advance();
        break;
      }
      raw += ch;
      advance();
    }
    return { type: "string", value: decodeStringEscapes(raw), line: startLine, column: startColumn };
  };

  function scanCode(stopAtClosingBrace) {
    const tokens = [];
    let braceDepth = 0;
    while (index < length) {
      const ch = source[index];
      if (stopAtClosingBrace && ch === "}" && braceDepth === 0) {
        advance();
        return tokens;
      }
      if (/\s/.test(ch)) {
        advance();
        continue;
      }
      if (ch === "/" && source[index + 1] === "/") {
        skipLine();
        continue;
      }
      if (ch === "/" && source[index + 1] === "*") {
        skipBlock();
        continue;
      }
      if (ch === "'" || ch === '"') {
        tokens.push(readString(ch));
        continue;
      }
      if (ch === "`") {
        tokens.push(readTemplate());
        continue;
      }
      if (/[A-Za-z_$]/.test(ch)) {
        const startLine = line;
        const startColumn = column;
        let value = "";
        while (index < length && /[A-Za-z0-9_$]/.test(source[index])) {
          value += source[index];
          advance();
        }
        tokens.push({ type: "ident", value, line: startLine, column: startColumn });
        continue;
      }
      if (stopAtClosingBrace) {
        if (ch === "{") braceDepth += 1;
        else if (ch === "}") braceDepth -= 1;
      }
      tokens.push({ type: "punct", value: ch, line, column });
      advance();
    }
    return tokens;
  }

  function readTemplate() {
    const startLine = line;
    const startColumn = column;
    advance();
    let value = "";
    const exprTokens = [];
    while (index < length) {
      const ch = source[index];
      if (ch === "\\") {
        value += ch;
        advance();
        if (index < length) {
          value += source[index];
          advance();
        }
        continue;
      }
      if (ch === "`") {
        advance();
        break;
      }
      if (ch === "$" && source[index + 1] === "{") {
        value += "${";
        advance(2);
        // Tokenize the interpolated expression too, so a loader such as
        // `${require("...")}` cannot hide inside template text.
        exprTokens.push(...scanCode(true));
        continue;
      }
      value += ch;
      advance();
    }
    return { type: "template", value, line: startLine, column: startColumn, exprTokens };
  }

  const flattenTemplates = (list) => {
    const flat = [];
    for (const token of list) {
      if (token.type === "template") {
        const { exprTokens, ...template } = token;
        flat.push(template);
        flat.push(...flattenTemplates(exprTokens));
      } else {
        flat.push(token);
      }
    }
    return flat;
  };

  return flattenTemplates(scanCode(false));
}

/** Module specifiers and rejected dynamic/require forms, with positions. */
function specifiersOf(source) {
  const tokens = tokenize(source);
  const found = [];
  const isPunct = (token, value) => token !== undefined && token.type === "punct" && token.value === value;
  const isIdent = (token, value) => token !== undefined && token.type === "ident" && token.value === value;

  // `const load = require; load(...)` is an actual aliased loader call; record
  // only those alias names and flag their call sites, not `obj.require` reads
  // or a locally declared identifier named `require`.
  const aliasNames = new Set();
  for (let i = 0; i < tokens.length; i++) {
    if (!isIdent(tokens[i], "require")) continue;
    if (isPunct(tokens[i + 1], "(") || (isPunct(tokens[i + 1], ".") && isIdent(tokens[i + 2], "resolve"))) continue;
    if (!isPunct(tokens[i - 1], "=")) continue;
    const lhs = tokens[i - 2];
    if (lhs !== undefined && lhs.type === "ident" && lhs.value !== "require") aliasNames.add(lhs.value);
  }

  for (let i = 0; i < tokens.length; i++) {
    const token = tokens[i];
    if (token.type !== "ident") continue;

    if (token.value === "import") {
      const next = tokens[i + 1];
      if (isPunct(next, ".")) continue; // import.meta
      if (isPunct(next, "(")) {
        found.push({ kind: "dynamic", line: token.line, column: token.column });
        continue;
      }
      if (next !== undefined && next.type === "string") {
        found.push({ kind: "static", specifier: next.value, line: next.line, column: next.column });
        continue;
      }
      if (next !== undefined && next.type === "template") {
        found.push({ kind: "template", line: next.line, column: next.column });
        continue;
      }
      let depth = 0;
      for (let j = i + 1; j < tokens.length && j < i + 500; j++) {
        const current = tokens[j];
        if (isPunct(current, "{")) depth += 1;
        else if (isPunct(current, "}")) depth = Math.max(0, depth - 1);
        else if (depth === 0 && isPunct(current, ";")) break;
        else if (depth === 0 && isPunct(current, "=")) break;
        else if (depth === 0 && isIdent(current, "from")) {
          const spec = tokens[j + 1];
          if (spec !== undefined && spec.type === "string") {
            found.push({ kind: "static", specifier: spec.value, line: spec.line, column: spec.column });
          } else if (spec !== undefined && spec.type === "template") {
            found.push({ kind: "template", line: spec.line, column: spec.column });
          } else {
            found.push({ kind: "dynamic", line: current.line, column: current.column });
          }
          break;
        }
      }
      continue;
    }

    if (token.value === "export") {
      let depth = 0;
      for (let j = i + 1; j < tokens.length && j < i + 500; j++) {
        const current = tokens[j];
        if (isPunct(current, "{")) depth += 1;
        else if (isPunct(current, "}")) depth = Math.max(0, depth - 1);
        else if (depth === 0 && isPunct(current, ";")) break;
        else if (depth === 0 && isPunct(current, "=")) break;
        else if (depth === 0 && isIdent(current, "from")) {
          const spec = tokens[j + 1];
          if (spec !== undefined && spec.type === "string") {
            found.push({ kind: "static", specifier: spec.value, line: spec.line, column: spec.column });
          } else if (spec !== undefined && spec.type === "template") {
            found.push({ kind: "template", line: spec.line, column: spec.column });
          } else {
            found.push({ kind: "dynamic", line: current.line, column: current.column });
          }
          break;
        }
      }
      continue;
    }

    if (token.value === "createRequire") {
      found.push({ kind: "createRequire", line: token.line, column: token.column });
      continue;
    }

    if (token.value === "require") {
      if (isPunct(tokens[i + 1], "(")) {
        found.push({ kind: "require", line: token.line, column: token.column });
      } else if (isPunct(tokens[i + 1], ".") && isIdent(tokens[i + 2], "resolve")) {
        found.push({ kind: "requireResolve", line: token.line, column: token.column });
      }
      continue;
    }

    if (aliasNames.has(token.value) && isPunct(tokens[i + 1], "(") && !isPunct(tokens[i - 1], ".")) {
      found.push({ kind: "requireAlias", line: token.line, column: token.column });
    }
  }
  return found;
}

function resolveSpecifier(file, specifier) {
  const clean = specifier.split(/[?#]/)[0].replaceAll("\\", "/");
  if (clean.startsWith(".") || clean.startsWith("/") || /^[A-Za-z]:\//.test(clean)) {
    return path.resolve(path.dirname(file), clean);
  }
  return null;
}

/** Whether a specifier reaches the vendored public layer, after resolution. */
function reachesVendorSg(file, specifier, vendorSgAbs) {
  const resolved = resolveSpecifier(file, specifier);
  if (resolved !== null) {
    const relative = path.relative(vendorSgAbs, resolved);
    return relative === "" || (!relative.startsWith("..") && !path.isAbsolute(relative));
  }
  // Bare specifiers cannot be resolved from the app directory; still reject
  // any direct spelling of the vendored path.
  return specifier.split(/[?#]/)[0].replaceAll("\\", "/").includes(VENDOR_SG);
}

function escapeRegExp(value) {
  return value.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/** The barrel must be exactly one export of the public index. */
function barrelProblem(barrelPath) {
  const text = stripComments(fs.readFileSync(barrelPath, "utf8")).trim();
  const expected = new RegExp(`^export\\s+\\*\\s+from\\s+["']${escapeRegExp(BARREL_SPECIFIER)}["'];?$`);
  if (!expected.test(text)) {
    return `the barrel must contain exactly one export * from "${BARREL_SPECIFIER}" (no extra imports/exports)`;
  }
  return null;
}

/** The violations for one app root. */
function scan(appDir, vendorSgAbs = DEFAULT_VENDOR_SG_ABS) {
  const srcRoot = path.join(appDir, "src");
  if (!fs.existsSync(srcRoot)) throw new Error(`no src directory at ${srcRoot} (pass --app <dir>)`);
  const files = walk(srcRoot);
  for (const entry of APP_ENTRIES) {
    const candidate = path.join(appDir, entry);
    if (fs.existsSync(candidate)) files.push(candidate);
  }
  const appName = path.basename(appDir);
  const displayRoot = path.join(appName, "src");
  const violations = [];

  const barrelPath = path.join(appDir, BARREL);
  if (!fs.existsSync(barrelPath)) {
    violations.push({ file: `${appName}/src/ui/solid-glass.ts`, line: 1, reason: "the Solid Glass barrel is missing" });
  } else {
    const problem = barrelProblem(barrelPath);
    if (problem !== null) {
      violations.push({ file: `${appName}/src/ui/solid-glass.ts`, line: 1, reason: problem });
    }
  }

  for (const file of files) {
    const relative = path.relative(srcRoot, file);
    const display = relative.startsWith("..")
      ? `${appName}/${path.basename(file)}`
      : `${displayRoot}/${relative}`.replaceAll("\\", "/");
    const isBarrel = path.resolve(file) === path.resolve(barrelPath);
    const source = fs.readFileSync(file, "utf8");

    if (!isBarrel) {
      for (const record of specifiersOf(source)) {
        if (record.kind === "dynamic") {
          violations.push({
            file: display,
            line: record.line,
            reason: "dynamic import() is not allowed — import the Solid Glass barrel statically",
          });
          continue;
        }
        if (record.kind === "require") {
          violations.push({
            file: display,
            line: record.line,
            reason: "require() is not allowed — import the Solid Glass barrel statically",
          });
          continue;
        }
        if (record.kind === "requireResolve") {
          violations.push({
            file: display,
            line: record.line,
            reason: "require.resolve() is not allowed — import the Solid Glass barrel statically",
          });
          continue;
        }
        if (record.kind === "requireAlias") {
          violations.push({
            file: display,
            line: record.line,
            reason: "require alias/reference is not allowed — import the Solid Glass barrel statically",
          });
          continue;
        }
        if (record.kind === "createRequire") {
          violations.push({
            file: display,
            line: record.line,
            reason: "createRequire() is not allowed — import the Solid Glass barrel statically",
          });
          continue;
        }
        if (record.kind === "template") {
          violations.push({
            file: display,
            line: record.line,
            reason: "a template-literal specifier is not allowed — use a static string for the Solid Glass barrel",
          });
          continue;
        }
        if (reachesVendorSg(file, record.specifier, vendorSgAbs)) {
          violations.push({
            file: display,
            line: record.line,
            reason: `imports "${record.specifier}" — the vendored Solid Glass layer is reachable only through ${path.join(appName, BARREL)}`,
          });
          continue;
        }
        if (record.specifier === "nsh/base" || record.specifier.startsWith("nsh/base/")) {
          violations.push({
            file: display,
            line: record.line,
            reason: `imports "${record.specifier}" directly — controls must come from ${path.join(appName, BARREL)}`,
          });
        }
      }
    }

    if (isBarrel) continue;
    const stripped = stripComments(source);
    const lines = stripped.split("\n");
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
// --self-test: the negative control. Every bypass the review reproduced is in
// the fixture; the clean twin must pass, and removing the bad files must restore
// a clean scan.

function runSelfTest() {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "solid-glass-imports-"));
  const app = path.join(dir, "apps", "fde2e-desk");
  const ui = path.join(app, "src", "ui");
  const screens = path.join(app, "src", "screens");
  const vendorSrc = path.join(app, "src", "vendor");
  const thirdPartySrc = path.join(app, "src", "third_party");
  const hiddenSrc = path.join(app, "src", ".hidden");
  const vendorSg = path.join(dir, "third_party", "nsh-solid-glass", "src", "sg");
  fs.mkdirSync(ui, { recursive: true });
  fs.mkdirSync(screens, { recursive: true });
  fs.mkdirSync(vendorSrc, { recursive: true });
  fs.mkdirSync(thirdPartySrc, { recursive: true });
  fs.mkdirSync(hiddenSrc, { recursive: true });
  fs.mkdirSync(vendorSg, { recursive: true });
  const write = (file, text) => fs.writeFileSync(file, `${text}\n`);
  const writeBarrel = (specifier) => write(path.join(ui, "solid-glass.ts"), `export * from "${specifier}";`);

  // Every bad specifier below uses a normalized relative path (`/./`,
  // `/../src`) and resolves against this fixture's matching vendor root, so
  // none can pass via the literal "third_party/nsh-solid-glass/src/sg"
  // substring shortcut. `VENDOR_REL` itself therefore must not contain it.
  const VENDOR_REL = "../../../../third_party/nsh-solid-glass/src/./sg";
  write(path.join(vendorSg, "index.ts"), "export {};");
  write(path.join(vendorSg, "ui.ts"), "export {};");
  write(path.join(app, "App.tsx"), 'import { Button } from "./src/ui/solid-glass";\nexport const ok = Button;');
  write(path.join(app, "App.ts"), 'export const entry = "clean";');
  writeBarrel(BARREL_SPECIFIER);
  write(
    path.join(ui, "good.ts"),
    'import { Badge } from "./solid-glass";\nexport const ok = Badge;\nconst holder = { require: (value) => value };\nexport const holderRequire = holder.require;\nexport function cleanRequireName() { const require = 1; return require; }',
  );
  write(
    path.join(ui, "good.tsx"),
    'import { Badge } from "./solid-glass";\nexport const ok = <View class="text-[13px] border-[1.5px]" />;',
  );
  write(path.join(screens, "comment.ts"), '// legacy bg-emerald-950 #ff0000 rounded-xl is only prose\nexport const ok = 1;');

  const problems = [];
  if (VENDOR_REL.includes(VENDOR_SG)) {
    problems.push("self-test fixtures must not contain the literal vendor substring");
  }
  const clean = scan(app, vendorSg);
  if (clean.length > 0) problems.push(`the clean fixture reports ${clean.length} violation(s): ${JSON.stringify(clean)}`);

  const badFiles = {
    "bad-direct.tsx": `import { Btn } from "${VENDOR_REL}/ui";\nexport const bad = Btn;`,
    "bad-dot.ts": `export { Btn } from "${VENDOR_REL}/./ui";`,
    "bad-dot-after-pkg.ts": 'export { Btn } from "../../../../third_party/nsh-solid-glass/./src/sg/ui";',
    "bad-dotdot.ts": 'export * from "../../../../third_party/nsh-solid-glass/src/../src/sg/ui";',
    "bad-multiline.tsx": `import {\n  Btn,\n  Chip,\n} from "${VENDOR_REL}/index";\nexport const bad = [Btn, Chip];`,
    "bad.jsx": `import { Btn } from "${VENDOR_REL}/ui";\nexport const bad = Btn;`,
    "bad-dynamic.ts": `export const load = () => import("${VENDOR_REL}/ui");`,
    "bad-require.ts": `const x = require("${VENDOR_REL}/ui");\nexport const bad = x;`,
    "bad-require-resolve.ts": `export const p = require.resolve("${VENDOR_REL}/ui");`,
    "bad-require-alias.ts": `const load = require;\nexport const bad = load("${VENDOR_REL}/ui");`,
    "bad-create-require.ts": `import { createRequire } from "node:module";\nconst req = createRequire(import.meta.url);\nexport const bad = req("${VENDOR_REL}/ui");`,
    "bad-template.ts": `export const load = () => import(\`${VENDOR_REL}/ui\`);`,
    "bad-template-static.ts": `import x from \`${VENDOR_REL}/ui\`;\nexport const bad = x;`,
    "bad-template-interpolation.ts": `const label = \`\${require("${VENDOR_REL}/index")}\`;\nexport const bad = label;`,
    "bad-unicode-escape.ts":
      'import { Btn } from "../../../../third_party/nsh-solid-glass/src/\\u0073g/ui";\nexport const bad = Btn;',
    "bad-hex-escape.ts":
      'import { Btn } from "../../../../third_party/nsh-solid-glass/src/\\x73g/ui";\nexport const bad = Btn;',
    "bad-base.tsx": 'import { Button as BaseButton } from "nsh/base";\nexport const bad = BaseButton;',
    "bad-style.tsx": 'export const bad = <View class="bg-black text-red-500 border-gray-200 rounded-xl" />;',
    "bad-arbitrary.tsx": 'export const bad = <View class="bg-[red] text-[10px] rounded-[9px]" />;',
    "bad-arbitrary-colours.tsx":
      'export const bad = (\n  <View class="text-[#fff]" />\n  <View class="shadow-[0_0_2px_black]" />\n  <View class="border-[1px_solid_red]" />\n  <View class="bg-[linear-gradient(red,blue)]" />\n);',
    "bad-hex.ts": 'export const bad = { color: "#12ab34" };',
  };
  for (const [name, text] of Object.entries(badFiles)) write(path.join(screens, name), text);
  write(path.join(vendorSrc, "bad-vendor-dir.ts"), `import { Btn } from "${VENDOR_REL}/ui";\nexport const bad = Btn;`);
  write(
    path.join(thirdPartySrc, "bad-third-party-dir.ts"),
    `import { Btn } from "${VENDOR_REL}/ui";\nexport const bad = Btn;`,
  );
  write(path.join(hiddenSrc, "bad-hidden-dir.ts"), `import { Btn } from "${VENDOR_REL}/ui";\nexport const bad = Btn;`);
  write(
    path.join(app, "App.ts"),
    `import { Btn } from "../../third_party/nsh-solid-glass/src/./sg/ui";\nexport const bad = Btn;`,
  );

  const bad = scan(app, vendorSg);
  const expect = (label, predicate) => {
    if (!bad.some(predicate)) problems.push(`missing violation: ${label}`);
  };
  expect("direct vendor import", (v) => v.file.endsWith("bad-direct.tsx") && v.reason.includes("vendored"));
  expect("normalized ./ vendor path", (v) => v.file.endsWith("bad-dot.ts") && v.reason.includes("vendored"));
  expect(
    "normalized package-dot vendor path",
    (v) => v.file.endsWith("bad-dot-after-pkg.ts") && v.reason.includes("vendored"),
  );
  expect("normalized ../ vendor path", (v) => v.file.endsWith("bad-dotdot.ts") && v.reason.includes("vendored"));
  expect("multi-line import", (v) => v.file.endsWith("bad-multiline.tsx") && v.reason.includes("vendored"));
  expect(".jsx import", (v) => v.file.endsWith("bad.jsx") && v.reason.includes("vendored"));
  expect("dynamic import", (v) => v.file.endsWith("bad-dynamic.ts") && v.reason.includes("dynamic import"));
  expect("require", (v) => v.file.endsWith("bad-require.ts") && v.reason.includes("require()"));
  expect("require.resolve", (v) => v.file.endsWith("bad-require-resolve.ts") && v.reason.includes("require.resolve()"));
  expect("aliased require", (v) => v.file.endsWith("bad-require-alias.ts") && v.reason.includes("require alias"));
  expect("createRequire", (v) => v.file.endsWith("bad-create-require.ts") && v.reason.includes("createRequire()"));
  expect("template dynamic import", (v) => v.file.endsWith("bad-template.ts") && v.reason.includes("dynamic import"));
  expect("template static specifier", (v) => v.file.endsWith("bad-template-static.ts") && v.reason.includes("template-literal"));
  expect(
    "template interpolation loader",
    (v) => v.file.endsWith("bad-template-interpolation.ts") && v.reason.includes("require()"),
  );
  expect("unicode escape specifier", (v) => v.file.endsWith("bad-unicode-escape.ts") && v.reason.includes("vendored"));
  expect("hex escape specifier", (v) => v.file.endsWith("bad-hex-escape.ts") && v.reason.includes("vendored"));
  expect("App.ts entry", (v) => v.file.endsWith("fde2e-desk/App.ts") && v.reason.includes("vendored"));
  expect("src/vendor import", (v) => v.file.endsWith("src/vendor/bad-vendor-dir.ts") && v.reason.includes("vendored"));
  expect(
    "src/third_party import",
    (v) => v.file.endsWith("src/third_party/bad-third-party-dir.ts") && v.reason.includes("vendored"),
  );
  expect("src/.hidden import", (v) => v.file.endsWith("src/.hidden/bad-hidden-dir.ts") && v.reason.includes("vendored"));
  expect("nsh/base import", (v) => v.file.endsWith("bad-base.tsx") && v.reason.includes("nsh/base"));
  expect("named colour class", (v) => v.file.endsWith("bad-style.tsx") && v.reason.includes("bg-black"));
  expect("arbitrary colour class", (v) => v.file.endsWith("bad-arbitrary.tsx") && v.reason.includes("bg-[red]"));
  expect("arbitrary hex colour", (v) => v.file.endsWith("bad-arbitrary-colours.tsx") && v.reason.includes("text-[#fff]"));
  expect(
    "arbitrary shadow",
    (v) => v.file.endsWith("bad-arbitrary-colours.tsx") && v.reason.includes("shadow-[0_0_2px_black]"),
  );
  expect(
    "arbitrary compound colour",
    (v) => v.file.endsWith("bad-arbitrary-colours.tsx") && v.reason.includes("border-[1px_solid_red]"),
  );
  expect(
    "arbitrary gradient colour",
    (v) => v.file.endsWith("bad-arbitrary-colours.tsx") && v.reason.includes("bg-[linear-gradient(red,blue)]"),
  );
  expect("literal hex", (v) => v.file.endsWith("bad-hex.ts") && v.reason.includes("#12ab34"));

  for (const name of Object.keys(badFiles)) fs.rmSync(path.join(screens, name));
  fs.rmSync(vendorSrc, { recursive: true, force: true });
  fs.rmSync(thirdPartySrc, { recursive: true, force: true });
  fs.rmSync(hiddenSrc, { recursive: true, force: true });
  write(path.join(app, "App.ts"), 'export const entry = "clean";');
  const cleanAgain = scan(app, vendorSg);
  if (cleanAgain.length > 0) problems.push(`the clean twin still reports ${cleanAgain.length} violation(s)`);

  writeBarrel("../../../../third_party/nsh-solid-glass/src/sg/ui");
  const drifted = scan(app, vendorSg);
  if (!drifted.some((v) => v.file.endsWith("src/ui/solid-glass.ts") && v.reason.includes("exactly one export"))) {
    problems.push("a drifted barrel (src/sg/ui) produced no barrel violation");
  }
  write(path.join(ui, "solid-glass.ts"), `export * from "${BARREL_SPECIFIER}";\nexport * from "nsh/base";\n`);
  const extraExport = scan(app, vendorSg);
  if (!extraExport.some((v) => v.file.endsWith("src/ui/solid-glass.ts") && v.reason.includes("exactly one export"))) {
    problems.push("a barrel with an extra nsh/base export produced no barrel violation");
  }
  writeBarrel(BARREL_SPECIFIER);

  fs.rmSync(dir, { recursive: true, force: true });

  if (problems.length > 0) {
    console.error("solid-glass-imports: self-test FAIL");
    for (const problem of problems) console.error(`  ${problem}`);
    return 1;
  }
  console.log(
    "solid-glass-imports: self-test PASS — normalized/direct/multiline/.jsx/dynamic/template vendor imports, template interpolation, JS string escapes, App.ts, src/vendor, src/third_party, src/.hidden, createRequire/require.resolve/aliased require calls, nsh/base, named/arbitrary compound colour+gradient+shadow styles and barrel drift are rejected; clean twin (incl. text-[13px], obj.require, local require) passes",
  );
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
  console.log(`solid-glass-imports: clean — only src/ui/solid-glass.ts reaches ${VENDOR_SG}/**, it is exactly the public index export, and no consumer uses nsh/base or legacy local styles`);
  return failed;
}

process.exit(main());
