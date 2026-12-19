#!/usr/bin/env node
// solid-glass-imports.mjs — the one door to the vendored Solid Glass layer.
//
// Policy: app source must not use Node/CommonJS module loaders at all. The
// gate is a strict, simple allowlist, not a JS loader-alias model:
//
//   1. Every scanned file is parsed in a TypeScript Program with forced module
//      detection (`moduleDetection: Force`) and walked as an AST.
//   2. Node/CJS loader mechanisms are forbidden in app source:
//        - any identifier named `require` or `createRequire` — references,
//          declarations, parameters, type references and property names
//          (including `foo.require`);
//        - any string literal or constant-evident string result (concat,
//          template, conditional) exactly `"require"` / `"createRequire"`
//          (e.g. `module["require"]`, `"requ" + "ire"`, `requ${"ire"}`);
//        - any import/export whose module specifier is `node:module` or
//          `module`, and any `import x = require(...)` (external module
//          reference only; TS namespace alias `import T = N.T` is allowed);
//        - `module.require`, `globalThis.require`, `global.require`,
//          `new require`, `require(...)`, aliases, destructuring, returned
//          values and parameter passing are all covered by the identifier ban.
//   3. Static `import`/`export` specifiers resolve against the vendor root and
//      `nsh/base` and are rejected on reach. Dynamic `import()` is allowed
//      ONLY with a directly inline compile-time constant argument (string
//      literal, no-substitution template, template of constant parts, binary
//      `+` of constants, conditional of constants) that resolves to a single
//      app-local path neither vendor SG nor `nsh/base`. Identifiers/variables
//      (including same-file/cross-file constants), calls and property-derived
//      arguments are rejected as non-static; multiple/unknown values fail
//      closed.
//   4. Any constant-evaluated string/template/binary-concat/conditional
//      expression whose runtime values reach vendor SG or `nsh/base` is
//      rejected regardless of use. Unknown branches, assignments or call
//      results poison the value to UNKNOWN and never collapse to a known
//      local path.
//   5. Style tokens are checked on AST string/template text and evaluated
//      constant concatenations/conditionals (comments ignored); named and
//      arbitrary colour/shadow/radius/literal-colour tokens are rejected while
//      non-colour arbitrary sizes such as `text-[13px]` stay clean.
//
// Exact scope: this gate does NOT claim to cover arbitrary obfuscation such as
// `eval`, `Function`, or dynamically computed property keys that avoid the
// loader identifiers/strings; those are outside this policy. Scan scope:
// `src/**` (including hidden dirs and vendor/third_party dirs; only `.nsh`,
// `node_modules`, `dist`, `.git` skipped) plus `App.*` entries including
// `App.ts`. Parse errors fail closed. The barrel must be exactly one static
// `export * from` statement.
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
const NODE_MODULE_SPECIFIERS = new Set(["node:module", "module"]);
const FORBIDDEN_LOADER_NAMES = new Set(["require", "createRequire"]);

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

const UNKNOWN = Symbol("unknown");
const NO_VALUE = Symbol("no_value");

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

function isAllowedLocalImportSpecifier(file, specifier, appDir, vendorSgAbs) {
  if (isNshBase(specifier) || reachesVendor(file, specifier, vendorSgAbs)) return false;
  const clean = specifier.split(/[?#]/)[0].replaceAll("\\", "/");
  const pathLike = clean.startsWith(".") || clean.startsWith("/") || /^[A-Za-z]:\//.test(clean);
  if (!pathLike) return false;
  const resolved = path.resolve(path.dirname(file), clean);
  const relative = path.relative(appDir, resolved);
  return relative === "" || (!relative.startsWith("..") && !path.isAbsolute(relative));
}

function escapeRegExp(value) {
  return value.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

function lineOf(sf, node) {
  return sf.getLineAndCharacterOfPosition(node.getStart(sf)).line + 1;
}

function lineOfPosition(sf, start) {
  if (start === undefined) return 1;
  return sf.getLineAndCharacterOfPosition(start).line + 1;
}

function firstStyleMatch(text) {
  for (const pattern of LEGACY_STYLE) {
    pattern.lastIndex = 0;
    const match = pattern.exec(text);
    if (match !== null) return match[0];
  }
  return null;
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

// ---------------------------------------------------------------------------
// Constant string evaluation with explicit unknown/no-value propagation

function dedupeStrings(values) {
  return [...new Set(values)].slice(0, 64);
}

function concatStrings(left, right) {
  if (!Array.isArray(left) || !Array.isArray(right)) return UNKNOWN;
  const out = [];
  for (const a of left) {
    for (const b of right) out.push(a + b);
  }
  return dedupeStrings(out);
}

/** Alternatives (conditional/logical): any unknown/no-value branch poisons. */
function unionAlternatives(values) {
  const out = [];
  for (const value of values) {
    if (!Array.isArray(value)) return UNKNOWN;
    out.push(...value);
  }
  return dedupeStrings(out);
}

function createSemanticContext(sf, checker) {
  const symbolValues = new Map();
  const resolvingSymbols = new Set();
  const assignmentsBySymbol = new Map();
  function collectAssignments(node) {
    if (
      ts.isBinaryExpression(node) &&
      node.operatorToken.kind === ts.SyntaxKind.EqualsToken &&
      ts.isIdentifier(node.left)
    ) {
      const symbol = checker.getSymbolAtLocation(node.left);
      if (symbol) {
        if (!assignmentsBySymbol.has(symbol)) assignmentsBySymbol.set(symbol, []);
        assignmentsBySymbol.get(symbol).push(node.right);
      }
    }
    ts.forEachChild(node, collectAssignments);
  }
  collectAssignments(sf);
  return { sf, checker, symbolValues, resolvingSymbols, assignmentsBySymbol };
}

function resolveSymbolValue(symbol, ctx) {
  if (!symbol) return NO_VALUE;
  if (ctx.symbolValues.has(symbol)) return ctx.symbolValues.get(symbol);
  if (ctx.resolvingSymbols.has(symbol)) return UNKNOWN;
  ctx.resolvingSymbols.add(symbol);
  const known = [];
  let unknown = false;
  let sawDeclaration = false;
  for (const declaration of symbol.declarations ?? []) {
    if (ts.isVariableDeclaration(declaration) && ts.isIdentifier(declaration.name)) {
      sawDeclaration = true;
      if (declaration.initializer) {
        const value = evaluateExpression(declaration.initializer, ctx);
        if (Array.isArray(value)) known.push(...value);
        else unknown = true;
      }
      continue;
    }
    unknown = true;
  }
  if (ctx.assignmentsBySymbol.has(symbol)) {
    for (const rhs of ctx.assignmentsBySymbol.get(symbol)) {
      const value = evaluateExpression(rhs, ctx);
      if (Array.isArray(value)) known.push(...value);
      else unknown = true;
    }
  }
  let result;
  if (unknown) result = UNKNOWN;
  else if (known.length > 0) result = dedupeStrings(known);
  else if (sawDeclaration) result = NO_VALUE;
  else result = NO_VALUE;
  ctx.resolvingSymbols.delete(symbol);
  ctx.symbolValues.set(symbol, result);
  return result;
}

function evaluateExpression(node, ctx) {
  const expr = unwrapExpression(node);
  if (!expr) return NO_VALUE;
  if (ts.isStringLiteral(expr) || ts.isNoSubstitutionTemplateLiteral(expr)) return [expr.text];
  if (ts.isTemplateExpression(expr)) {
    let values = [expr.head.text];
    for (const span of expr.templateSpans) {
      const spanValue = evaluateExpression(span.expression, ctx);
      if (!Array.isArray(spanValue)) return UNKNOWN;
      const next = [];
      for (const prefix of values) {
        for (const part of spanValue) next.push(prefix + part + span.literal.text);
      }
      values = dedupeStrings(next);
    }
    return values;
  }
  if (ts.isBinaryExpression(expr)) {
    const operator = expr.operatorToken.kind;
    if (operator === ts.SyntaxKind.PlusToken) {
      return concatStrings(evaluateExpression(expr.left, ctx), evaluateExpression(expr.right, ctx));
    }
    if (operator === ts.SyntaxKind.CommaToken) return evaluateExpression(expr.right, ctx);
    if (
      operator === ts.SyntaxKind.BarBarToken ||
      operator === ts.SyntaxKind.QuestionQuestionToken ||
      operator === ts.SyntaxKind.AmpersandAmpersandToken
    ) {
      return unionAlternatives([evaluateExpression(expr.left, ctx), evaluateExpression(expr.right, ctx)]);
    }
    if (operator === ts.SyntaxKind.EqualsToken) return evaluateExpression(expr.right, ctx);
    return UNKNOWN;
  }
  if (ts.isConditionalExpression(expr)) {
    return unionAlternatives([evaluateExpression(expr.whenTrue, ctx), evaluateExpression(expr.whenFalse, ctx)]);
  }
  if (ts.isIdentifier(expr)) {
    const symbol = ctx.checker.getSymbolAtLocation(expr);
    if (symbol && symbol.declarations && symbol.declarations.length > 0) {
      return resolveSymbolValue(symbol, ctx);
    }
    return UNKNOWN;
  }
  return UNKNOWN;
}

/**
 * Inline-only constant evaluation for dynamic import(): returns string
 * alternatives only for expressions written directly at the call site
 * (string literal, no-substitution template, template of constant parts,
 * binary `+` of constants, conditional of constants). Identifiers, variables,
 * calls and property-derived expressions return null so they are rejected.
 */
function inlineConstantStrings(node) {
  const expr = unwrapExpression(node);
  if (!expr) return null;
  if (ts.isStringLiteral(expr) || ts.isNoSubstitutionTemplateLiteral(expr)) return [expr.text];
  if (ts.isTemplateExpression(expr)) {
    let values = [expr.head.text];
    for (const span of expr.templateSpans) {
      const spanValue = inlineConstantStrings(span.expression);
      if (!Array.isArray(spanValue)) return null;
      const next = [];
      for (const prefix of values) {
        for (const part of spanValue) next.push(prefix + part + span.literal.text);
      }
      values = dedupeStrings(next);
    }
    return values;
  }
  if (ts.isBinaryExpression(expr) && expr.operatorToken.kind === ts.SyntaxKind.PlusToken) {
    const left = inlineConstantStrings(expr.left);
    const right = inlineConstantStrings(expr.right);
    return Array.isArray(left) && Array.isArray(right) ? concatStrings(left, right) : null;
  }
  if (ts.isConditionalExpression(expr)) {
    const whenTrue = inlineConstantStrings(expr.whenTrue);
    const whenFalse = inlineConstantStrings(expr.whenFalse);
    if (!Array.isArray(whenTrue) || !Array.isArray(whenFalse)) return null;
    return dedupeStrings([...whenTrue, ...whenFalse]);
  }
  return null;
}

// ---------------------------------------------------------------------------
// Scan

function createProgram(files) {
  return ts.createProgram({
    rootNames: files.map((file) => path.resolve(file)),
    options: {
      allowJs: true,
      checkJs: false,
      noEmit: true,
      noResolve: true,
      noLib: true,
      skipLibCheck: true,
      types: [],
      moduleDetection: ts.ModuleDetectionKind.Force,
      target: ts.ScriptTarget.ESNext,
      module: ts.ModuleKind.ESNext,
      jsx: ts.JsxEmit.Preserve,
    },
  });
}

function barrelProblem(barrelPath, program) {
  const absolute = path.resolve(barrelPath);
  const sf =
    program.getSourceFile(absolute) ??
    (() => {
      const source = fs.readFileSync(barrelPath, "utf8");
      return ts.createSourceFile(absolute, source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TS);
    })();
  const parseErrors = (sf.parseDiagnostics ?? []).map((diagnostic) =>
    ts.flattenDiagnosticMessageText(diagnostic.messageText, " "),
  );
  if (parseErrors.length > 0) return `the barrel has a parse error: ${parseErrors[0]}`;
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
  const program = createProgram(files);
  const checker = program.getTypeChecker();

  if (!fs.existsSync(barrelPath)) {
    violations.push({ file: `${appName}/src/ui/solid-glass.ts`, line: 1, reason: "the Solid Glass barrel is missing" });
  } else {
    const problem = barrelProblem(barrelPath, program);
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
    const sf =
      program.getSourceFile(path.resolve(file)) ??
      ts.createSourceFile(
        path.resolve(file),
        fs.readFileSync(file, "utf8"),
        ts.ScriptTarget.Latest,
        true,
        ts.ScriptKind.JSX,
      );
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
      const reason = `TypeScript parse error: ${ts.flattenDiagnosticMessageText(diagnostic.messageText, " ")} — fail closed`;
      const key = `${position}:${reason}`;
      if (!seen.has(key)) {
        seen.add(key);
        violations.push({ file: display, line: position, reason });
      }
    }

    const ctx = createSemanticContext(sf, checker);
    const reportString = (node, value) => {
      if (isNshBase(value)) {
        add(node, `references "${value}" directly — controls must come from ${path.join(appName, BARREL)}`);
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
    const checkStringValues = (node, value) => {
      for (const text of value) {
        if (FORBIDDEN_LOADER_NAMES.has(text)) {
          add(
            node,
            `evaluates to forbidden Node/CJS loader name "${text}" — app source must not use Node/CommonJS loaders`,
          );
        }
        checkStyle(node, text);
        reportString(node, text);
      }
    };

    function visit(node) {
      if (ts.isIdentifier(node) && FORBIDDEN_LOADER_NAMES.has(node.text)) {
        add(
          node,
          `uses forbidden Node/CJS loader identifier "${node.text}" — app source must not use Node/CommonJS loaders`,
        );
      }

      if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) {
        if (FORBIDDEN_LOADER_NAMES.has(node.text)) {
          add(
            node,
            `contains forbidden Node/CJS loader name "${node.text}" — app source must not use Node/CommonJS loaders`,
          );
        }
        checkStyle(node, node.text);
        reportString(node, node.text);
      } else if (ts.isTemplateExpression(node)) {
        checkStyle(node.head, node.head.text);
        for (const span of node.templateSpans) checkStyle(span.literal, span.literal.text);
        const value = evaluateExpression(node, ctx);
        if (Array.isArray(value)) checkStringValues(node, value);
      } else if (ts.isBinaryExpression(node) || ts.isConditionalExpression(node)) {
        const value = evaluateExpression(node, ctx);
        if (Array.isArray(value)) checkStringValues(node, value);
      }

      if (ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) {
        const specifier = node.moduleSpecifier;
        if (specifier && (ts.isNoSubstitutionTemplateLiteral(specifier) || ts.isTemplateExpression(specifier))) {
          add(node, "template-literal specifier is not allowed — use a static string for the Solid Glass barrel");
        }
        if (
          specifier &&
          (ts.isStringLiteral(specifier) || ts.isNoSubstitutionTemplateLiteral(specifier)) &&
          NODE_MODULE_SPECIFIERS.has(specifier.text)
        ) {
          add(
            node,
            `imports/exports "${specifier.text}" — Node/CJS loader module is forbidden in app source`,
          );
        }
      }
      if (ts.isImportEqualsDeclaration(node) && ts.isExternalModuleReference(node.moduleReference)) {
        add(node, "import = require is forbidden — app source must not use Node/CJS loaders");
      }

      if (ts.isCallExpression(node) && node.expression.kind === ts.SyntaxKind.ImportKeyword) {
        const arg = node.arguments[0];
        const values = arg ? inlineConstantStrings(arg) : null;
        if (!arg || !Array.isArray(values) || values.length !== 1) {
          add(
            node,
            "dynamic import() requires a direct inline static constant specifier (non-constant, variable, unknown, or ambiguous arguments are rejected) — import the Solid Glass barrel statically",
          );
        } else {
          const specifier = values[0];
          if (NODE_MODULE_SPECIFIERS.has(specifier)) {
            add(node, `dynamic import() of "${specifier}" — Node/CJS loader module is forbidden in app source`);
          } else if (!isAllowedLocalImportSpecifier(file, specifier, appDir, vendorSgAbs)) {
            add(
              node,
              `dynamic import() targeting "${specifier}" is not allowed — only inline static app-local non-vendor paths are allowed`,
            );
          }
        }
      }

      ts.forEachChild(node, visit);
    }
    visit(sf);
  }
  return violations;
}

// ---------------------------------------------------------------------------
// --self-test: the negative control. Every rule and previously reproduced
// bypass is in the fixture; the clean twin must pass, and removing the bad
// files must restore a clean scan.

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
      "export const globalRef = globalThis;",
      'export const label = "required";',
    ].join("\n"),
  );
  write(
    path.join(ui, "good.tsx"),
    [
      'import { Badge } from "./solid-glass";',
      "export const ok = <View class=\"text-[13px] border-[1.5px]\">Don't</View>;",
      'export const cleanConcat = <View class={"text-[13px]" + ""} />;',
      'export const cleanTemplate = <View class={`text-[13px]${""}`} />;',
    ].join("\n"),
  );
  write(
    path.join(ui, "good-dynamic-import.ts"),
    [
      'export const loadLocal = () => import("./local-helper");',
      'export const loadLocalConcat = () => import("./local" + "-helper");',
      "export const loadLocalTemplate = () => import(`./local-helper`);",
      'export const loadLocalTemplateConst = () => import(`./local-${"helper"}`);',
      'export const loadLocalConditionalSame = () => import(true ? "./local-helper" : "./local-helper");',
    ].join("\n"),
  );
  write(
    path.join(ui, "good-import-equals.ts"),
    "namespace N {\n  export type T = string;\n}\nimport Alias = N.T;\nexport type X = Alias;",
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
    "bad-dynamic-var.ts": 'declare const target: string;\nexport const load = () => import(target);',
    "bad-dynamic-identifier.ts":
      'const target = "./local-helper";\nexport const load = () => import(target);',
    "shared-target.ts": 'export const target = "./local-helper";',
    "bad-dynamic-cross-file.ts":
      'import { target } from "./shared-target";\nexport const load = () => import(target);',
    "bad-dynamic-add-assign.ts":
      'let target = "./local-helper";\ndeclare const dyn: string;\ntarget += dyn;\nexport const load = () => import(target);',
    "bad-dynamic-and-assign.ts":
      'let target = "./local-helper";\ndeclare let dyn: string;\ntarget &&= dyn;\nexport const load = () => import(target);',
    "bad-dynamic-destruct-array.ts":
      'let target = "./local-helper";\ndeclare let dyn: string;\n[target] = [dyn];\nexport const load = () => import(target);',
    "bad-dynamic-destruct-object.ts":
      'let target = "./local-helper";\ndeclare let dyn: string;\n({ x: target } = { x: dyn });\nexport const load = () => import(target);',
    "bad-dynamic-for-of.ts":
      'let target = "./local-helper";\ndeclare const dyns: string[];\nfor (target of dyns) {}\nexport const load = () => import(target);',
    "bad-dynamic-multiple.ts":
      'declare const flag: boolean;\nexport const load = () => import(flag ? "./local-a" : "./local-b");',
    "bad-dynamic-conditional-unknown.ts":
      'declare const cond: boolean;\ndeclare function getPath(): string;\nexport const load = () => import(cond ? "./local-helper" : getPath());',
    "bad-dynamic-conditional-no-value.ts":
      'declare const cond: boolean;\ndeclare let dyn: string;\nexport const load = () => import(cond ? "./local-helper" : dyn);',
    "bad-dynamic-call-unknown.ts":
      'declare function getPath(): string;\nconst target = getPath();\nexport const load = () => import(target);',
    "bad-dynamic-assignment-unknown.ts":
      'let target = "./local-helper";\ndeclare let dyn: string;\ntarget = dyn;\nexport const load = () => import(target);',
    "bad-dynamic-call-assignment-unknown.ts":
      'let target = "./local-helper";\ndeclare function getPath(): string;\ntarget = getPath();\nexport const load = () => import(target);',
    "bad-require.ts": `const x = require("${VENDOR_REL}/ui");\nexport const bad = x;`,
    "bad-require-dynamic.ts": 'declare const target: string;\nexport const bad = require(target);',
    "bad-require-resolve.ts": `export const p = require.resolve("${VENDOR_REL}/ui");`,
    "bad-require-alias.ts": `const load = require;\nexport const bad = load("${VENDOR_REL}/ui");`,
    "bad-require-module-alias.ts": `const r = module.require;\nexport const bad = r("${VENDOR_REL}/ui");`,
    "bad-require-paren-alias.ts": `const r = (require);\nexport const bad = r("${VENDOR_REL}/ui");`,
    "bad-require-call.ts": `export const bad = require.call(null, "${VENDOR_REL}/ui");`,
    "bad-require-optional.ts": `export const bad = require?.("${VENDOR_REL}/ui");`,
    "bad-require-element-resolve.ts": `export const bad = require["resolve"]("${VENDOR_REL}/ui");`,
    "bad-require-bind.ts": `export const bad = require.bind(null)("${VENDOR_REL}/ui");`,
    "bad-require-return-call.ts": 'const get = () => require;\nget.call(null)("./local-helper");',
    "bad-require-return-bind.ts": 'const get = () => require;\nget.bind(null)("./local-helper");',
    "bad-require-new.ts": 'export const bad = new require("./local-helper");',
    "bad-require-global.ts": 'export const bad = global.require("./local-helper");',
    "bad-require-parameter.ts":
      'function call(fn) {\n  return fn("./local-helper");\n}\nexport const bad = call(require);',
    "bad-require-parameter-name.ts": 'export function f(require) {\n  return require("./local-helper");\n}',
    "bad-declare-require.ts":
      'declare const require: (specifier: string) => unknown;\nexport const bad = require("./local-helper");',
    "bad-static-local-require.ts": 'export const bad = require("./local-helper");',
    "bad-create-require.ts": `import { createRequire } from "node:module";\nconst req = createRequire(import.meta.url);\nexport const bad = req("${VENDOR_REL}/ui");`,
    "bad-namespace-create-require.ts":
      'import * as nodeModule from "node:module";\nconst req = nodeModule.createRequire(import.meta.url);\ndeclare const target: string;\nexport const bad = req(target);',
    "bad-default-create-require.ts":
      'import nodeModule from "node:module";\nconst req = nodeModule.createRequire(import.meta.url);\ndeclare const target: string;\nexport const bad = req(target);',
    "bad-module-element-create-require.ts":
      'const req = module["createRequire"](import.meta.url);\ndeclare const target: string;\nexport const bad = req(target);',
    "bad-module-element-require.ts": 'export const bad = module["require"];',
    "bad-string-require-key.ts": 'const o = { "require": 1 };\nexport const bad = o;',
    "bad-concat-require.ts": 'const name = "requ" + "ire";\nexport const bad = name;',
    "bad-template-require.ts": 'const name = `requ${"ire"}`;\nexport const bad = name;',
    "bad-concat-create-require.ts": 'const name = "create" + "Require";\nexport const bad = name;',
    "bad-template-create-require.ts": 'const name = `create${"Require"}`;\nexport const bad = name;',
    "bad-node-module-import.ts": 'import builtins from "node:module";\nexport const bad = builtins;',
    "bad-module-export.ts": 'export { builtinModules } from "module";',
    "bad-import-equals-require.ts": 'import fs = require("fs");\nexport const bad = fs;',
    "bad-reexport-node-module.ts": 'export { createRequire } from "node:module";',
    "bad-cross-file-alias.ts": "export const r = require;",
    "bad-cross-file-consumer.ts": 'import { r } from "./bad-cross-file-alias";\nexport const bad = r("./local-helper");',
    "bad-destructure-module-require.ts":
      "const { require: r } = module;\ndeclare const target: string;\nexport const bad = r(target);",
    "bad-destructure-require-resolve.ts":
      "const { resolve } = require;\ndeclare const target: string;\nexport const bad = resolve(target);",
    "bad-object-alias-require.ts":
      "const o = { r: require };\ndeclare const target: string;\nexport const bad = o.r(target);",
    "bad-object-method-require.ts":
      "const o = { r() { return require; } };\ndeclare const target: string;\nexport const bad = o.r()(target);",
    "bad-return-alias-require.ts":
      "const get = () => require;\ndeclare const target: string;\nexport const bad = get()(target);",
    "bad-global-this-require.ts":
      "declare const target: string;\nexport const bad = globalThis.require?.(target);",
    "bad-template.ts": `export const load = () => import(\`${VENDOR_REL}/ui\`);`,
    "bad-template-static.ts": `import x from \`${VENDOR_REL}/ui\`;\nexport const bad = x;`,
    "bad-template-interpolation.ts": `const label = \`\${require("${VENDOR_REL}/index")}\`;\nexport const bad = label;`,
    "bad-template-regex-interp.ts": `const bad = \`\${ /}/.test("}") ? require("${VENDOR_REL}/ui") : "" }\`;`,
    "bad-regex-quote.ts": `const re = /"/;\nexport const bad = require("${VENDOR_REL}/ui");`,
    "bad-jsx-apostrophe.tsx": `<Text>Don't</Text>;\nexport const bad = require("${VENDOR_REL}/ui");`,
    "bad-jsx-apostrophe.jsx": `<Text>Don't</Text>;\nexport const bad = require("${VENDOR_REL}/ui");`,
    "bad-concat-vendor.ts": 'const p = "../../../../third_party/nsh-solid-glass/src/./" + "sg/ui";\nexport const load = () => import(p);',
    "bad-template-concat-vendor.ts": 'const p = `../../../../third_party/nsh-solid-glass/src/./${"sg"}/ui`;\nexport const load = () => import(p);',
    "bad-unicode-escape.ts": 'import { Btn } from "../../../../third_party/nsh-solid-glass/src/\\u0073g/ui";\nexport const bad = Btn;',
    "bad-hex-escape.ts": 'import { Btn } from "../../../../third_party/nsh-solid-glass/src/\\x73g/ui";\nexport const bad = Btn;',
    "bad-base.tsx": 'import { Button as BaseButton } from "nsh/base";\nexport const bad = BaseButton;',
    "bad-style.tsx": 'export const bad = <View class="bg-black text-red-500 border-gray-200 rounded-xl" />;',
    "bad-arbitrary.tsx": 'export const bad = <View class="bg-[red] text-[10px] rounded-[9px]" />;',
    "bad-arbitrary-colours.tsx":
      'export const bad = (\n  <View class="text-[#fff]" />\n  <View class="shadow-[0_0_2px_black]" />\n  <View class="border-[1px_solid_red]" />\n  <View class="bg-[linear-gradient(red,blue)]" />\n);',
    "bad-style-concat.tsx": 'export const bad = <View class={"bg-" + "red-500"} />;',
    "bad-style-template.tsx": 'export const bad = <View class={`bg-${"red-500"}`} />;',
    "bad-style-conditional.tsx":
      'declare const flag: boolean;\nexport const bad = <View class={flag ? "bg-" + "red-500" : "text-[13px]"} />;',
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
  const expectFile = (label, suffix) => {
    expect(label, (v) => v.file.endsWith(suffix));
  };
  const expectLoader = (label, suffix) => {
    expect(label, (v) => v.file.endsWith(suffix) && /Node\/CJS loader/i.test(v.reason));
  };
  const expectDynamic = (label, suffix, extra) => {
    expect(
      label,
      (v) =>
        v.file.endsWith(suffix) &&
        v.reason.includes("dynamic import") &&
        (extra === undefined || v.reason.includes(extra)),
    );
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
  expectDynamic("dynamic import non-constant", "bad-dynamic-var.ts", "non-constant");
  expectDynamic("dynamic import identifier", "bad-dynamic-identifier.ts", "non-constant");
  expectDynamic("dynamic import cross-file const", "bad-dynamic-cross-file.ts", "non-constant");
  expectDynamic("dynamic import add-assign", "bad-dynamic-add-assign.ts", "non-constant");
  expectDynamic("dynamic import and-assign", "bad-dynamic-and-assign.ts", "non-constant");
  expectDynamic("dynamic import array destructure", "bad-dynamic-destruct-array.ts", "non-constant");
  expectDynamic("dynamic import object destructure", "bad-dynamic-destruct-object.ts", "non-constant");
  expectDynamic("dynamic import for-of assignment", "bad-dynamic-for-of.ts", "non-constant");
  expectDynamic("dynamic import multiple static", "bad-dynamic-multiple.ts", "non-constant");
  expectDynamic("dynamic import conditional unknown", "bad-dynamic-conditional-unknown.ts", "non-constant");
  expectDynamic("dynamic import conditional no-value", "bad-dynamic-conditional-no-value.ts", "non-constant");
  expectDynamic("dynamic import call result unknown", "bad-dynamic-call-unknown.ts", "non-constant");
  expectDynamic("dynamic import assignment unknown", "bad-dynamic-assignment-unknown.ts", "non-constant");
  expectDynamic("dynamic import call assignment unknown", "bad-dynamic-call-assignment-unknown.ts", "non-constant");
  expectLoader("require", "bad-require.ts");
  expectLoader("require non-constant", "bad-require-dynamic.ts");
  expectLoader("require.resolve", "bad-require-resolve.ts");
  expectLoader("aliased require", "bad-require-alias.ts");
  expectLoader("module.require alias", "bad-require-module-alias.ts");
  expectLoader("parenthesized require alias", "bad-require-paren-alias.ts");
  expectLoader("require.call", "bad-require-call.ts");
  expectLoader("require?.()", "bad-require-optional.ts");
  expectLoader("require['resolve']", "bad-require-element-resolve.ts");
  expectLoader("require.bind()()", "bad-require-bind.ts");
  expectLoader("returned require .call", "bad-require-return-call.ts");
  expectLoader("returned require .bind", "bad-require-return-bind.ts");
  expectLoader("new require", "bad-require-new.ts");
  expectLoader("global.require", "bad-require-global.ts");
  expectLoader("parameter passing require", "bad-require-parameter.ts");
  expectLoader("parameter named require", "bad-require-parameter-name.ts");
  expectLoader("declare const require", "bad-declare-require.ts");
  expectLoader("static local require banned", "bad-static-local-require.ts");
  expectLoader("createRequire", "bad-create-require.ts");
  expectLoader("namespace import createRequire", "bad-namespace-create-require.ts");
  expectLoader("default import createRequire", "bad-default-create-require.ts");
  expectLoader("module['createRequire']", "bad-module-element-create-require.ts");
  expectLoader("module['require']", "bad-module-element-require.ts");
  expectLoader("string require key", "bad-string-require-key.ts");
  expectLoader("concat require name", "bad-concat-require.ts");
  expectLoader("template require name", "bad-template-require.ts");
  expectLoader("concat createRequire name", "bad-concat-create-require.ts");
  expectLoader("template createRequire name", "bad-template-create-require.ts");
  expectLoader("node:module import", "bad-node-module-import.ts");
  expectLoader("module export", "bad-module-export.ts");
  expectLoader("import = require", "bad-import-equals-require.ts");
  expectLoader("re-export node:module createRequire", "bad-reexport-node-module.ts");
  expectLoader("cross-file alias require", "bad-cross-file-alias.ts");
  expectLoader("destructured module.require", "bad-destructure-module-require.ts");
  expectLoader("destructured require.resolve", "bad-destructure-require-resolve.ts");
  expectLoader("object alias require", "bad-object-alias-require.ts");
  expectLoader("object method require alias", "bad-object-method-require.ts");
  expectLoader("returned require alias", "bad-return-alias-require.ts");
  expectLoader("globalThis.require", "bad-global-this-require.ts");
  expect("template dynamic import", (v) => v.file.endsWith("bad-template.ts") && v.reason.includes("dynamic import"));
  expect("template static specifier", (v) => v.file.endsWith("bad-template-static.ts") && v.reason.includes("template-literal"));
  expectLoader("template interpolation loader", "bad-template-interpolation.ts");
  expectLoader("template regex interpolation loader", "bad-template-regex-interp.ts");
  expectLoader("regex literal quote", "bad-regex-quote.ts");
  expectLoader("JSX apostrophe .tsx", "bad-jsx-apostrophe.tsx");
  expectLoader("JSX apostrophe .jsx", "bad-jsx-apostrophe.jsx");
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
  expect("binary concat style", (v) => v.file.endsWith("bad-style-concat.tsx") && v.reason.includes("bg-red-500"));
  expect("template concat style", (v) => v.file.endsWith("bad-style-template.tsx") && v.reason.includes("bg-red-500"));
  expect(
    "conditional concat style",
    (v) => v.file.endsWith("bad-style-conditional.tsx") && v.reason.includes("bg-red-500"),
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
    "solid-glass-imports: self-test PASS — strict Node/CJS loader ban: require/createRequire identifiers, strings, node:module/module imports/exports, import = require, aliases/destructuring/return/parameter/new/global/globalThis, static + dynamic import vendor/nsh-base reach, unknown conditional/assignment/call propagation, hidden/vendor dirs, concat/template/conditional styles and barrel drift rejected; clean twin (static app-local dynamic import, text-[13px] concat, globalThis reference) passes",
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
