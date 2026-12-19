#!/usr/bin/env node
// solid-glass-imports.mjs — the one door to the vendored Solid Glass layer.
//
// `third_party/nsh-solid-glass` is a git submodule at the repo root, pinned to
// a public tag (see INTEGRATION.md §2). Its public entry is `src/sg/index.ts`,
// and `apps/fde2e-desk/src/ui/solid-glass.ts` is the consumer's only barrel.
//
// Import/reach detection uses the TypeScript compiler API (`typescript`) to
// parse every scanned file (.ts/.tsx/.mts/.cts/.js/.jsx/.mjs/.cjs) and walk
// the AST. It is not a hand-written lexer:
//
//   1. Only the barrel may reach `third_party/nsh-solid-glass/src/sg/**`, and
//      the barrel must be exactly one `export * from` of the public index
//      (no extra `nsh/base` or demo export). Any constant string/template/
//      binary-concat expression whose resolved path or value reaches the
//      vendor root or `nsh/base` is rejected wherever it appears — static
//      imports/exports, `import()`, `require()`, `module.require`,
//      `require.resolve`, `createRequire`, aliases/variables, object
//      properties, JSX, template interpolations and regex-adjacent code.
//   2. Consumer files must not use indirect loaders (`require`, `module.require`,
//      `require.resolve`, `require.call/apply/bind/[...]`, `createRequire`,
//      aliases of those, or `import()`). Property calls like `obj.require(...)`
//      or `holder.require(...)` are ordinary methods, not module loaders.
//      Loader calls with non-constant arguments are rejected (fail closed).
//   3. Consumer files must not carry old shadcn/Tailwind colour utilities
//      (named, or arbitrary colour/shadow values), rounding utilities or
//      literal colours. Style tokens are checked in AST string/template text
//      (comments are ignored). Arbitrary non-colour sizes such as
//      `text-[13px]` are allowed. Surfaces come from SG materials and theme
//      tokens.
//
// All `src/**` code files are scanned, including hidden dirs and any
// `vendor`/`third_party` subdirectory; only `.nsh`, `node_modules`, `dist` and
// `.git` are skipped. `App.*` entries including `App.ts` are scanned too.
// Parse errors fail closed.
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
import ts from "typescript";

const HERE = path.dirname(fileURLToPath(import.meta.url));
const ROOT = path.resolve(HERE, "..");
const DEFAULT_APP = path.join(ROOT, "apps", "fde2e-desk");

const BARREL = path.join("src", "ui", "solid-glass.ts");
const BARREL_SPECIFIER = "../../../../third_party/nsh-solid-glass/src/sg/index";
const VENDOR_SG = "third_party/nsh-solid-glass/src/sg";
const DEFAULT_VENDOR_SG_ABS = path.resolve(ROOT, VENDOR_SG);
const CODE_FILE = /\.(?:ts|tsx|mts|cts|js|jsx|mjs|cjs)$/i;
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

/** The old local style vocabulary, checked in AST string/template text. */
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

function scriptKindFor(file) {
  const ext = path.extname(file).toLowerCase();
  if (ext === ".tsx") return ts.ScriptKind.TSX;
  if (ext === ".ts" || ext === ".mts" || ext === ".cts") return ts.ScriptKind.TS;
  // JSX script kind parses both plain JS and JSX in .js/.jsx/.mjs/.cjs.
  return ts.ScriptKind.JSX;
}

function parseSource(file, source) {
  return ts.createSourceFile(file, source, ts.ScriptTarget.Latest, true, scriptKindFor(file));
}

function parseErrorMessages(sf) {
  const diagnostics = sf.parseDiagnostics ?? [];
  return diagnostics.map((diagnostic) => ts.flattenDiagnosticMessageText(diagnostic.messageText, " "));
}

function unwrapExpression(node) {
  let current = node;
  while (
    current &&
    (ts.isParenthesizedExpression(current) ||
      ts.isAsExpression(current) ||
      ts.isTypeAssertionExpression(current) ||
      ts.isNonNullExpression(current) ||
      ts.isSatisfiesExpression(current))
  ) {
    current = current.expression;
  }
  return current;
}

/** Constant-evaluate string literals, no-substitution templates, templates
 *  with constant spans, binary `+` concatenations and equal-branch ternaries. */
function constantString(node) {
  const expr = unwrapExpression(node);
  if (!expr) return null;
  if (ts.isStringLiteral(expr) || ts.isNoSubstitutionTemplateLiteral(expr)) return expr.text;
  if (ts.isTemplateExpression(expr)) {
    let value = expr.head.text;
    for (const span of expr.templateSpans) {
      const part = constantString(span.expression);
      if (part === null) return null;
      value += part + span.literal.text;
    }
    return value;
  }
  if (ts.isBinaryExpression(expr) && expr.operatorToken.kind === ts.SyntaxKind.PlusToken) {
    const left = constantString(expr.left);
    const right = constantString(expr.right);
    return left === null || right === null ? null : left + right;
  }
  if (ts.isConditionalExpression(expr)) {
    const whenTrue = constantString(expr.whenTrue);
    const whenFalse = constantString(expr.whenFalse);
    return whenTrue !== null && whenTrue === whenFalse ? whenTrue : null;
  }
  return null;
}

function isNshBase(value) {
  return value === "nsh/base" || value.startsWith("nsh/base/");
}

function resolveSpecifier(file, specifier) {
  const clean = specifier.split(/[?#]/)[0].replaceAll("\\", "/");
  if (clean.startsWith(".") || clean.startsWith("/") || /^[A-Za-z]:\//.test(clean)) {
    return path.resolve(path.dirname(file), clean);
  }
  return null;
}

function reachesVendor(file, specifier, vendorSgAbs) {
  const normalized = specifier.split(/[?#]/)[0].replaceAll("\\", "/");
  const resolved = resolveSpecifier(file, specifier);
  if (resolved !== null) {
    const relative = path.relative(vendorSgAbs, resolved);
    if (relative === "" || (!relative.startsWith("..") && !path.isAbsolute(relative))) return true;
  }
  return normalized.includes(VENDOR_SG);
}

function escapeRegExp(value) {
  return value.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

function lineOf(sf, node) {
  const start = node.getStart(sf);
  return sf.getLineAndCharacterOfPosition(start).line + 1;
}

/** The barrel must be exactly one static `export * from "<specifier>";`. */
function barrelProblem(barrelPath) {
  const source = fs.readFileSync(barrelPath, "utf8");
  const sf = parseSource(barrelPath, source);
  const parseErrors = parseErrorMessages(sf);
  if (parseErrors.length > 0) {
    return `the barrel has a parse error: ${parseErrors[0]}`;
  }
  if (sf.statements.length !== 1) {
    return `the barrel must contain exactly one export * from "${BARREL_SPECIFIER}" (no extra imports/exports)`;
  }
  const statement = sf.statements[0];
  if (
    !ts.isExportDeclaration(statement) ||
    statement.exportClause !== undefined ||
    statement.isTypeOnly ||
    !statement.moduleSpecifier ||
    !ts.isStringLiteral(statement.moduleSpecifier) ||
    statement.moduleSpecifier.text !== BARREL_SPECIFIER
  ) {
    return `the barrel must contain exactly one export * from "${BARREL_SPECIFIER}" (no extra imports/exports)`;
  }
  return null;
}

const LOADER_KIND = {
  REQUIRE: "require",
  REQUIRE_RESOLVE: "requireResolve",
  REQUIRE_INDIRECT: "requireIndirect",
  CREATE_REQUIRE: "createRequire",
};

/** Classify a reference that denotes a module loader (direct or alias). */
function loaderReferenceKind(node, aliases) {
  const expr = unwrapExpression(node);
  if (!expr) return null;
  if (ts.isIdentifier(expr)) {
    if (expr.text === "require") return LOADER_KIND.REQUIRE;
    if (expr.text === "createRequire") return LOADER_KIND.CREATE_REQUIRE;
    return aliases.get(expr.text) ?? null;
  }
  if (ts.isPropertyAccessExpression(expr)) {
    const property = expr.name.text;
    const object = unwrapExpression(expr.expression);
    if (ts.isIdentifier(object)) {
      if (object.text === "require") {
        if (property === "resolve") return LOADER_KIND.REQUIRE_RESOLVE;
        return LOADER_KIND.REQUIRE_INDIRECT;
      }
      if (object.text === "module" && property === "require") return LOADER_KIND.REQUIRE;
      if (object.text === "module" && property === "createRequire") return LOADER_KIND.CREATE_REQUIRE;
    }
    const inner = loaderReferenceKind(expr.expression, aliases);
    if (inner !== null) {
      if (property === "resolve" && (inner === LOADER_KIND.REQUIRE || inner === LOADER_KIND.REQUIRE_RESOLVE)) {
        return LOADER_KIND.REQUIRE_RESOLVE;
      }
      if (property === "call" || property === "apply" || property === "bind") return inner;
    }
    return null;
  }
  if (ts.isElementAccessExpression(expr)) {
    const key = constantString(expr.argumentExpression);
    const object = unwrapExpression(expr.expression);
    if (ts.isIdentifier(object) && object.text === "require") {
      if (key === "resolve") return LOADER_KIND.REQUIRE_RESOLVE;
      return LOADER_KIND.REQUIRE_INDIRECT;
    }
    if (ts.isIdentifier(object) && object.text === "module" && key === "require") return LOADER_KIND.REQUIRE;
    const inner = loaderReferenceKind(expr.expression, aliases);
    if (inner !== null) {
      if (key === "resolve" && (inner === LOADER_KIND.REQUIRE || inner === LOADER_KIND.REQUIRE_RESOLVE)) {
        return LOADER_KIND.REQUIRE_RESOLVE;
      }
      if (key === "call" || key === "apply" || key === "bind") return inner;
      return LOADER_KIND.REQUIRE_INDIRECT;
    }
    return null;
  }
  if (ts.isCallExpression(expr)) {
    if (expr.expression.kind === ts.SyntaxKind.ImportKeyword) return null;
    return loaderReferenceKind(expr.expression, aliases);
  }
  if (ts.isBinaryExpression(expr)) {
    const operator = expr.operatorToken.kind;
    if (operator === ts.SyntaxKind.CommaToken) return loaderReferenceKind(expr.right, aliases);
    if (
      operator === ts.SyntaxKind.BarBarToken ||
      operator === ts.SyntaxKind.QuestionQuestionToken ||
      operator === ts.SyntaxKind.AmpersandAmpersandToken
    ) {
      return loaderReferenceKind(expr.left, aliases) ?? loaderReferenceKind(expr.right, aliases);
    }
  }
  if (ts.isConditionalExpression(expr)) {
    return loaderReferenceKind(expr.whenTrue, aliases) ?? loaderReferenceKind(expr.whenFalse, aliases);
  }
  return null;
}

/** Collect aliases of loader references (variables, assignments, import aliases). */
function collectLoaderAliases(sf) {
  const candidates = [];
  const staticAliases = new Map();
  function visit(node) {
    if (ts.isImportDeclaration(node) && node.importClause) {
      const bindings = node.importClause.namedBindings;
      if (bindings && ts.isNamedImports(bindings)) {
        for (const element of bindings.elements) {
          const imported = element.propertyName ? element.propertyName.text : element.name.text;
          if (imported === "createRequire") staticAliases.set(element.name.text, LOADER_KIND.CREATE_REQUIRE);
        }
      } else if (node.importClause.name && node.importClause.name.text === "createRequire") {
        staticAliases.set(node.importClause.name.text, LOADER_KIND.CREATE_REQUIRE);
      }
    }
    if (ts.isVariableDeclaration(node) && ts.isIdentifier(node.name) && node.initializer) {
      candidates.push({ name: node.name.text, init: node.initializer });
    }
    if (
      ts.isBinaryExpression(node) &&
      node.operatorToken.kind === ts.SyntaxKind.EqualsToken &&
      ts.isIdentifier(node.left)
    ) {
      candidates.push({ name: node.left.text, init: node.right });
    }
    ts.forEachChild(node, visit);
  }
  visit(sf);

  const aliases = new Map(staticAliases);
  let changed = true;
  while (changed) {
    changed = false;
    for (const candidate of candidates) {
      const kind = loaderReferenceKind(candidate.init, aliases);
      if (kind !== null && aliases.get(candidate.name) !== kind) {
        aliases.set(candidate.name, kind);
        changed = true;
      }
    }
  }
  return aliases;
}

function firstStyleMatch(text) {
  for (const pattern of LEGACY_STYLE) {
    pattern.lastIndex = 0;
    const match = pattern.exec(text);
    if (match !== null) return match[0];
  }
  return null;
}

function loaderCallReason(callee, kind, hasNonConstantArg) {
  const unwrapped = unwrapExpression(callee);
  const aliasCall =
    ts.isIdentifier(unwrapped) && unwrapped.text !== "require" && unwrapped.text !== "createRequire";
  const suffix = hasNonConstantArg ? " (non-constant specifier is rejected)" : "";
  if (kind === LOADER_KIND.REQUIRE) {
    if (aliasCall) return `require alias call is not allowed — import the Solid Glass barrel statically${suffix}`;
    return `require() is not allowed — import the Solid Glass barrel statically${suffix}`;
  }
  if (kind === LOADER_KIND.REQUIRE_RESOLVE) {
    return `require.resolve() is not allowed — import the Solid Glass barrel statically${suffix}`;
  }
  if (kind === LOADER_KIND.REQUIRE_INDIRECT) {
    return `require indirect call (call/apply/bind/[...]/alias) is not allowed — import the Solid Glass barrel statically${suffix}`;
  }
  if (kind === LOADER_KIND.CREATE_REQUIRE) {
    return `createRequire() is not allowed — import the Solid Glass barrel statically${suffix}`;
  }
  return `indirect module loader is not allowed — import the Solid Glass barrel statically${suffix}`;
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
    if (path.resolve(file) === path.resolve(barrelPath)) continue;
    const relative = path.relative(srcRoot, file);
    const display = relative.startsWith("..")
      ? `${appName}/${path.basename(file)}`
      : `${displayRoot}/${relative}`.replaceAll("\\", "/");
    const source = fs.readFileSync(file, "utf8");
    const sf = parseSource(file, source);
    const seen = new Set();
    const add = (node, reason) => {
      const line = lineOf(sf, node);
      const key = `${line}:${reason}`;
      if (seen.has(key)) return;
      seen.add(key);
      violations.push({ file: display, line, reason });
    };

    for (const diagnostic of sf.parseDiagnostics ?? []) {
      const position = lineOfPosition(sf, diagnostic.start);
      const reason = `TypeScript parse error: ${ts.flattenDiagnosticMessageText(diagnostic.messageText, " ")} — fail closed`;      const key = `${position}:${reason}`;
      if (!seen.has(key)) {
        seen.add(key);
        violations.push({ file: display, line: position, reason });
      }
    }

    const aliases = collectLoaderAliases(sf);
    const reportString = (node, value) => {
      if (isNshBase(value)) {
        add(
          node,
          `references "${value}" directly — controls must come from ${path.join(appName, BARREL)}`,
        );
      } else if (reachesVendor(file, value, vendorSgAbs)) {
        add(
          node,
          `references "${value}" — the vendored Solid Glass layer is reachable only through ${path.join(appName, BARREL)}`,
        );
      }
    };
    const checkStyle = (node, text) => {
      const match = firstStyleMatch(text);
      if (match !== null) {
        add(node, `legacy local style "${match}" — use Solid Glass materials/tones, not hand-picked colours or radii`);
      }
    };

    function visit(node) {
      if (ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) {
        const specifier = node.moduleSpecifier;
        if (
          specifier &&
          (ts.isNoSubstitutionTemplateLiteral(specifier) || ts.isTemplateExpression(specifier))
        ) {
          add(node, "template-literal specifier is not allowed — use a static string for the Solid Glass barrel");
        }
      }
      if (ts.isImportEqualsDeclaration(node) && ts.isExternalModuleReference(node.moduleReference)) {
        add(node, "require() is not allowed — import the Solid Glass barrel statically");
      }

      if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) {
        checkStyle(node, node.text);
        reportString(node, node.text);
      } else if (ts.isTemplateExpression(node)) {
        checkStyle(node.head, node.head.text);
        for (const span of node.templateSpans) checkStyle(span.literal, span.literal.text);
        const value = constantString(node);
        if (value !== null) reportString(node, value);
      } else if (ts.isBinaryExpression(node) || ts.isConditionalExpression(node)) {
        const value = constantString(node);
        if (value !== null) reportString(node, value);
      }

      if (ts.isCallExpression(node)) {
        const callee = node.expression;
        const firstArg = node.arguments[0];
        const specifier = firstArg ? constantString(firstArg) : null;
        const hasNonConstantArg = firstArg !== undefined && specifier === null;
        if (callee.kind === ts.SyntaxKind.ImportKeyword) {
          add(
            node,
            hasNonConstantArg
              ? "dynamic import() with a non-constant specifier is not allowed — import the Solid Glass barrel statically"
              : "dynamic import() is not allowed — import the Solid Glass barrel statically",
          );
        } else {
          const kind = loaderReferenceKind(callee, aliases);
          if (kind !== null) add(node, loaderCallReason(callee, kind, hasNonConstantArg));
        }
      }

      ts.forEachChild(node, visit);
    }
    visit(sf);
  }
  return violations;
}

function lineOfPosition(sf, start) {
  if (start === undefined) return 1;
  return sf.getLineAndCharacterOfPosition(start).line + 1;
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
    [
      'import { Badge } from "./solid-glass";',
      "export const ok = Badge;",
      'const holder = { require: (value) => value };',
      "export const holderRequire = holder.require;",
      'export const holderCall = holder.require("./solid-glass");',
      'const obj = { require: (value) => value };',
      "export const objRequire = obj.require;",
      'export const objCall = obj.require("./other");',
      "export function cleanRequireName() { const require = 1; return require; }",
    ].join("\n"),
  );
  write(
    path.join(ui, "good.tsx"),
    'import { Badge } from "./solid-glass";\nexport const ok = <View class="text-[13px] border-[1.5px]">Don\'t</View>;',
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
    "bad-dynamic-var.ts": 'const target = "not-vendor";\nexport const load = () => import(target);',
    "bad-require.ts": `const x = require("${VENDOR_REL}/ui");\nexport const bad = x;`,
    "bad-require-dynamic.ts": 'const target = "not-vendor";\nexport const bad = require(target);',
    "bad-require-resolve.ts": `export const p = require.resolve("${VENDOR_REL}/ui");`,
    "bad-require-alias.ts": `const load = require;\nexport const bad = load("${VENDOR_REL}/ui");`,
    "bad-require-module-alias.ts": `const r = module.require;\nexport const bad = r("${VENDOR_REL}/ui");`,
    "bad-require-paren-alias.ts": `const r = (require);\nexport const bad = r("${VENDOR_REL}/ui");`,
    "bad-require-call.ts": `export const bad = require.call(null, "${VENDOR_REL}/ui");`,
    "bad-require-optional.ts": `export const bad = require?.("${VENDOR_REL}/ui");`,
    "bad-require-element-resolve.ts": `export const bad = require["resolve"]("${VENDOR_REL}/ui");`,
    "bad-require-bind.ts": `export const bad = require.bind(null)("${VENDOR_REL}/ui");`,
    "bad-create-require.ts": `import { createRequire } from "node:module";\nconst req = createRequire(import.meta.url);\nexport const bad = req("${VENDOR_REL}/ui");`,
    "bad-template.ts": `export const load = () => import(\`${VENDOR_REL}/ui\`);`,
    "bad-template-static.ts": `import x from \`${VENDOR_REL}/ui\`;\nexport const bad = x;`,
    "bad-template-interpolation.ts": `const label = \`\${require("${VENDOR_REL}/index")}\`;\nexport const bad = label;`,
    "bad-template-regex-interp.ts": `const bad = \`\${ /}/.test("}") ? require("${VENDOR_REL}/ui") : "" }\`;`,
    "bad-regex-quote.ts": `const re = /"/;\nexport const bad = require("${VENDOR_REL}/ui");`,
    "bad-jsx-apostrophe.tsx": `<Text>Don't</Text>;\nexport const bad = require("${VENDOR_REL}/ui");`,
    "bad-jsx-apostrophe.jsx": `<Text>Don't</Text>;\nexport const bad = require("${VENDOR_REL}/ui");`,
    "bad-concat-vendor.ts": `const p = "../../../../third_party/nsh-solid-glass/src/./" + "sg/ui";\nexport const load = () => import(p);`,
    "bad-template-concat-vendor.ts": `const p = \`../../../../third_party/nsh-solid-glass/src/./\${"sg"}/ui\`;\nexport const load = () => import(p);`,
    "bad-unicode-escape.ts": 'import { Btn } from "../../../../third_party/nsh-solid-glass/src/\\u0073g/ui";\nexport const bad = Btn;',
    "bad-hex-escape.ts": 'import { Btn } from "../../../../third_party/nsh-solid-glass/src/\\x73g/ui";\nexport const bad = Btn;',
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
  expect(
    "dynamic import non-constant",
    (v) => v.file.endsWith("bad-dynamic-var.ts") && v.reason.includes("non-constant specifier"),
  );
  expect("require", (v) => v.file.endsWith("bad-require.ts") && v.reason.includes("require()"));
  expect(
    "require non-constant",
    (v) => v.file.endsWith("bad-require-dynamic.ts") && v.reason.includes("non-constant specifier"),
  );
  expect("require.resolve", (v) => v.file.endsWith("bad-require-resolve.ts") && v.reason.includes("require.resolve()"));
  expect("aliased require", (v) => v.file.endsWith("bad-require-alias.ts") && v.reason.includes("require alias"));
  expect(
    "module.require alias",
    (v) => v.file.endsWith("bad-require-module-alias.ts") && v.reason.includes("require alias"),
  );
  expect(
    "parenthesized require alias",
    (v) => v.file.endsWith("bad-require-paren-alias.ts") && v.reason.includes("require alias"),
  );
  expect(
    "require.call",
    (v) => v.file.endsWith("bad-require-call.ts") && v.reason.includes("require indirect"),
  );
  expect("require?.()", (v) => v.file.endsWith("bad-require-optional.ts") && v.reason.includes("require()"));
  expect(
    "require['resolve']",
    (v) => v.file.endsWith("bad-require-element-resolve.ts") && v.reason.includes("require.resolve()"),
  );
  expect(
    "require.bind()()",
    (v) => v.file.endsWith("bad-require-bind.ts") && v.reason.includes("require indirect"),
  );
  expect("createRequire", (v) => v.file.endsWith("bad-create-require.ts") && v.reason.includes("createRequire()"));
  expect("template dynamic import", (v) => v.file.endsWith("bad-template.ts") && v.reason.includes("dynamic import"));
  expect("template static specifier", (v) => v.file.endsWith("bad-template-static.ts") && v.reason.includes("template-literal"));
  expect(
    "template interpolation loader",
    (v) => v.file.endsWith("bad-template-interpolation.ts") && v.reason.includes("require()"),
  );
  expect(
    "template regex interpolation loader",
    (v) => v.file.endsWith("bad-template-regex-interp.ts") && v.reason.includes("require()"),
  );
  expect("regex literal quote", (v) => v.file.endsWith("bad-regex-quote.ts") && v.reason.includes("require()"));
  expect("JSX apostrophe .tsx", (v) => v.file.endsWith("bad-jsx-apostrophe.tsx") && v.reason.includes("require()"));
  expect("JSX apostrophe .jsx", (v) => v.file.endsWith("bad-jsx-apostrophe.jsx") && v.reason.includes("require()"));
  expect("binary concat vendor", (v) => v.file.endsWith("bad-concat-vendor.ts") && v.reason.includes("vendored"));
  expect(
    "template concat vendor",
    (v) => v.file.endsWith("bad-template-concat-vendor.ts") && v.reason.includes("vendored"),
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
    "solid-glass-imports: self-test PASS — TypeScript AST parser: vendor/nsh-base string/template/concat reach, import/export/import()/require/module.require/require.resolve/require.call/require?./require[...]/require.bind/createRequire/aliases, template interpolation and regex/JSX edge cases, App.ts/src vendor/src third_party/src hidden, named/arbitrary compound colour+gradient+shadow styles and barrel drift are rejected; clean twin (incl. holder.require/obj.require, text-[13px], local require) passes",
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
