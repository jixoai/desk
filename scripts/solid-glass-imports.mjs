#!/usr/bin/env node
// solid-glass-imports.mjs — the one door to the vendored Solid Glass layer.
//
// `third_party/nsh-solid-glass` is a git submodule at the repo root, pinned to
// a public tag (see INTEGRATION.md §2). Its public entry is `src/sg/index.ts`,
// and `apps/fde2e-desk/src/ui/solid-glass.ts` is the consumer's only barrel.
//
// Detection uses the TypeScript compiler API: every scanned file is parsed in
// a Program (`ts.createProgram` + `checker.getSymbolAtLocation`) so lexical
// scopes, shadowed names and aliases are resolved instead of matched by text.
//
//   1. Only the barrel may reach `third_party/nsh-solid-glass/src/sg/**`, and
//      the barrel must be exactly one static `export * from` of the public
//      index (no extra `nsh/base` or demo export). Every constant string,
//      template, binary concat and conditional result is checked wherever it
//      appears — imports/exports, `import()`, require loaders, object values,
//      template interpolations, JSX and literals — against the vendor root and
//      `nsh/base`, regardless of how it is used.
//   2. Loader invocations (`import()`, `require`, `module.require`,
//      `require.resolve`, `require.call/apply/bind/[...]`, `require?.()`,
//      `createRequire`, and aliases through imports/default/namespace,
//      destructuring, objects, returned functions and `globalThis.require`)
//      are resolved as values. A loader call is allowed only with a single
//      static constant relative/absolute path inside the app that does not
//      reach vendor SG or `nsh/base`; non-static arguments fail closed.
//      `createRequire` calls and indirect `call`/`apply`/`bind`/`[...]`
//      invocations are always rejected. Property methods such as
//      `holder.require(...)`/`obj.require(...)` and locally shadowed
//      `require`/alias names are not loaders and stay clean.
//   3. Consumer files must not carry old shadcn/Tailwind colour utilities
//      (named, or arbitrary colour/shadow values), rounding utilities or
//      literal colours. Style tokens are checked on AST string/template text
//      and evaluated constant concatenations (comments ignored). Arbitrary
//      non-colour sizes such as `text-[13px]` are allowed.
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
const NODE_MODULE_SPECIFIERS = new Set(["node:module", "module"]);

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

const LOADER_KIND = {
  REQUIRE: "require",
  REQUIRE_RESOLVE: "requireResolve",
  REQUIRE_INDIRECT: "requireIndirect",
  CREATE_REQUIRE: "createRequire",
};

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

function isAllowedLocalLoaderSpecifier(file, specifier, appDir, vendorSgAbs) {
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
// Semantic value evaluation

function loaderValue(loader, callResult = null) {
  return { type: "loader", loader, callResult };
}

function stringsValue(values) {
  return { type: "strings", values: [...new Set(values)] };
}

const MODULE_VALUE = { type: "module" };
const GLOBAL_VALUE = { type: "global" };

function stringValuesOf(value) {
  return value && value.type === "strings" ? value.values : null;
}

function mergeValues(a, b) {
  if (!a) return b ?? null;
  if (!b) return a;
  if (a.type === "loader" || b.type === "loader") {
    if (a.type === "loader" && b.type === "loader") {
      if (a.loader === b.loader) return a;
      return loaderValue(a.loader, a.callResult ?? b.callResult);
    }
    return a.type === "loader" ? a : b;
  }
  if (a.type === "strings" && b.type === "strings") return stringsValue([...a.values, ...b.values]);
  if (a.type === "object" && b.type === "object") {
    const props = new Map(a.props);
    for (const [key, value] of b.props) props.set(key, mergeValues(props.get(key), value));
    return { type: "object", props };
  }
  if (a.type === "function" && b.type === "function") {
    return { type: "function", returns: mergeValues(a.returns, b.returns) };
  }
  if (a.type === "module" || b.type === "module") return MODULE_VALUE;
  if (a.type === "global" || b.type === "global") return GLOBAL_VALUE;
  if (a.type === "array" && b.type === "array") {
    const length = Math.max(a.items.length, b.items.length);
    const items = [];
    for (let i = 0; i < length; i++) items.push(mergeValues(a.items[i] ?? null, b.items[i] ?? null));
    return { type: "array", items };
  }
  return a;
}

function mergeMany(values) {
  let merged = null;
  for (const value of values) merged = mergeValues(merged, value);
  return merged;
}

function concatStringSets(left, right) {
  const values = [];
  for (const a of left) {
    for (const b of right) values.push(a + b);
  }
  return values.slice(0, 64);
}

function resolvePropertyValue(source, key) {
  if (!source) return null;
  if (source.type === "loader") {
    if (key === "resolve") return loaderValue(LOADER_KIND.REQUIRE_RESOLVE);
    return loaderValue(
      LOADER_KIND.REQUIRE_INDIRECT,
      loaderValue(LOADER_KIND.REQUIRE_INDIRECT, null),
    );
  }
  if (source.type === "module") {
    if (key === "require") return loaderValue(LOADER_KIND.REQUIRE);
    if (key === "createRequire") {
      return loaderValue(LOADER_KIND.CREATE_REQUIRE, loaderValue(LOADER_KIND.REQUIRE));
    }
    if (key === null) return loaderValue(LOADER_KIND.REQUIRE_INDIRECT, loaderValue(LOADER_KIND.REQUIRE_INDIRECT));
    return null;
  }
  if (source.type === "global") {
    if (key === "require") return loaderValue(LOADER_KIND.REQUIRE);
    if (key === "module") return MODULE_VALUE;
    if (key === "createRequire") {
      return loaderValue(LOADER_KIND.CREATE_REQUIRE, loaderValue(LOADER_KIND.REQUIRE));
    }
    return null;
  }
  if (source.type === "object") return key !== null ? source.props.get(key) ?? null : null;
  if (source.type === "array" && key !== null) {
    const index = Number(key);
    if (Number.isInteger(index)) return source.items[index] ?? null;
  }
  return null;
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

function findImportDeclaration(node) {
  let current = node;
  while (current) {
    if (ts.isImportDeclaration(current)) return current;
    current = current.parent;
  }
  return null;
}

function importBindingValue(declaration, ctx) {
  const importDecl = findImportDeclaration(declaration);
  if (!importDecl || !ts.isStringLiteral(importDecl.moduleSpecifier)) return null;
  const source = importDecl.moduleSpecifier.text;
  if (ts.isNamespaceImport(declaration)) {
    return NODE_MODULE_SPECIFIERS.has(source) ? MODULE_VALUE : null;
  }
  if (ts.isImportClause(declaration)) {
    return NODE_MODULE_SPECIFIERS.has(source) ? MODULE_VALUE : null;
  }
  if (ts.isImportSpecifier(declaration)) {
    const importedName = declaration.propertyName ? declaration.propertyName.text : declaration.name.text;
    if (importedName === "createRequire") {
      return loaderValue(LOADER_KIND.CREATE_REQUIRE, loaderValue(LOADER_KIND.REQUIRE));
    }
    if (NODE_MODULE_SPECIFIERS.has(source) && importedName === "default") return MODULE_VALUE;
    if (NODE_MODULE_SPECIFIERS.has(source) && importedName === "require") return loaderValue(LOADER_KIND.REQUIRE);
  }
  return null;
}

function propertyKeyName(name, ctx) {
  if (!name) return null;
  if (
    ts.isIdentifier(name) ||
    ts.isStringLiteral(name) ||
    ts.isNoSubstitutionTemplateLiteral(name) ||
    ts.isNumericLiteral(name)
  ) {
    return name.text;
  }
  if (ts.isComputedPropertyName(name)) {
    const values = stringValuesOf(evaluateExpression(name.expression, ctx));
    return values && values.length === 1 ? values[0] : null;
  }
  return null;
}

function valueFromBindingPattern(pattern, source, targetSymbol, ctx) {
  if (!pattern) return null;
  if (ts.isObjectBindingPattern(pattern)) {
    for (const element of pattern.elements) {
      if (ts.isOmittedExpression(element)) continue;
      const key = element.propertyName
        ? propertyKeyName(element.propertyName, ctx)
        : ts.isIdentifier(element.name)
          ? element.name.text
          : null;
      const propertyValue = resolvePropertyValue(source, key);
      if (ts.isIdentifier(element.name)) {
        const symbol = ctx.checker.getSymbolAtLocation(element.name);
        if (symbol === targetSymbol) return propertyValue;
      } else if (ts.isObjectBindingPattern(element.name) || ts.isArrayBindingPattern(element.name)) {
        const nested = valueFromBindingPattern(element.name, propertyValue, targetSymbol, ctx);
        if (nested) return nested;
      }
    }
    return null;
  }
  if (ts.isArrayBindingPattern(pattern)) {
    const items = source && source.type === "array" ? source.items : null;
    if (!items) return null;
    let index = 0;
    for (const element of pattern.elements) {
      if (ts.isOmittedExpression(element)) {
        index += 1;
        continue;
      }
      const item = items[index++] ?? null;
      if (ts.isIdentifier(element.name)) {
        const symbol = ctx.checker.getSymbolAtLocation(element.name);
        if (symbol === targetSymbol) return item;
      } else if (ts.isObjectBindingPattern(element.name) || ts.isArrayBindingPattern(element.name)) {
        const nested = valueFromBindingPattern(element.name, item, targetSymbol, ctx);
        if (nested) return nested;
      }
    }
  }
  return null;
}

function evaluateFunctionReturns(fn, ctx) {
  const body = fn.body;
  if (!body) return null;
  if (!ts.isBlock(body)) return evaluateExpression(body, ctx);
  let returned = null;
  function collectReturns(node) {
    if (node !== fn && (ts.isFunctionLike(node) || ts.isClassLike(node))) return;
    if (ts.isReturnStatement(node)) {
      if (node.expression) returned = mergeValues(returned, evaluateExpression(node.expression, ctx));
      return;
    }
    ts.forEachChild(node, collectReturns);
  }
  collectReturns(body);
  return returned;
}

function resolveSymbolValue(symbol, ctx) {
  if (!symbol) return null;
  if (ctx.symbolValues.has(symbol)) return ctx.symbolValues.get(symbol);
  if (ctx.resolvingSymbols.has(symbol)) return null;
  ctx.resolvingSymbols.add(symbol);
  let value = null;
  const declarations = symbol.declarations ?? [];
  for (const declaration of declarations) {
    let candidate = null;
    if (ts.isVariableDeclaration(declaration)) {
      if (ts.isIdentifier(declaration.name)) {
        if (declaration.initializer) candidate = evaluateExpression(declaration.initializer, ctx);
      } else if (ts.isObjectBindingPattern(declaration.name) || ts.isArrayBindingPattern(declaration.name)) {
        const source = declaration.initializer ? evaluateExpression(declaration.initializer, ctx) : null;
        candidate = valueFromBindingPattern(declaration.name, source, symbol, ctx);
      }
    } else if (ts.isBindingElement(declaration)) {
      const pattern = declaration.parent;
      if (
        pattern &&
        (ts.isObjectBindingPattern(pattern) || ts.isArrayBindingPattern(pattern)) &&
        pattern.parent &&
        ts.isVariableDeclaration(pattern.parent) &&
        pattern.parent.initializer
      ) {
        const source = evaluateExpression(pattern.parent.initializer, ctx);
        candidate = valueFromBindingPattern(pattern, source, symbol, ctx);
      }
    } else if (ts.isFunctionDeclaration(declaration)) {
      candidate = { type: "function", returns: evaluateFunctionReturns(declaration, ctx) };
    } else if (
      ts.isImportSpecifier(declaration) ||
      ts.isImportClause(declaration) ||
      ts.isNamespaceImport(declaration)
    ) {
      candidate = importBindingValue(declaration, ctx);
    }
    if (candidate) value = mergeValues(value, candidate);
  }
  for (const rhs of ctx.assignmentsBySymbol.get(symbol) ?? []) {
    value = mergeValues(value, evaluateExpression(rhs, ctx));
  }
  ctx.resolvingSymbols.delete(symbol);
  ctx.symbolValues.set(symbol, value);
  return value;
}

function evaluateExpression(node, ctx) {
  const expr = unwrapExpression(node);
  if (!expr) return null;
  if (ts.isStringLiteral(expr) || ts.isNoSubstitutionTemplateLiteral(expr)) {
    return stringsValue([expr.text]);
  }
  if (ts.isNumericLiteral(expr)) return stringsValue([expr.text]);
  if (expr.kind === ts.SyntaxKind.TrueKeyword) return stringsValue(["true"]);
  if (expr.kind === ts.SyntaxKind.FalseKeyword) return stringsValue(["false"]);
  if (ts.isTemplateExpression(expr)) {
    let values = [expr.head.text];
    for (const span of expr.templateSpans) {
      const spanValues = stringValuesOf(evaluateExpression(span.expression, ctx));
      if (!spanValues) return null;
      const next = [];
      for (const prefix of values) {
        for (const part of spanValues) next.push(prefix + part + span.literal.text);
      }
      values = [...new Set(next)].slice(0, 64);
    }
    return stringsValue(values);
  }
  if (ts.isBinaryExpression(expr)) {
    const operator = expr.operatorToken.kind;
    if (operator === ts.SyntaxKind.PlusToken) {
      const left = stringValuesOf(evaluateExpression(expr.left, ctx));
      const right = stringValuesOf(evaluateExpression(expr.right, ctx));
      return left && right ? stringsValue(concatStringSets(left, right)) : null;
    }
    if (operator === ts.SyntaxKind.CommaToken) return evaluateExpression(expr.right, ctx);
    if (
      operator === ts.SyntaxKind.BarBarToken ||
      operator === ts.SyntaxKind.QuestionQuestionToken ||
      operator === ts.SyntaxKind.AmpersandAmpersandToken
    ) {
      return mergeValues(evaluateExpression(expr.left, ctx), evaluateExpression(expr.right, ctx));
    }
    if (operator === ts.SyntaxKind.EqualsToken) return evaluateExpression(expr.right, ctx);
    return null;
  }
  if (ts.isConditionalExpression(expr)) {
    return mergeValues(evaluateExpression(expr.whenTrue, ctx), evaluateExpression(expr.whenFalse, ctx));
  }
  if (ts.isIdentifier(expr)) {
    const symbol = ctx.checker.getSymbolAtLocation(expr);
    if (symbol && symbol.declarations && symbol.declarations.length > 0) {
      return resolveSymbolValue(symbol, ctx);
    }
    if (expr.text === "require") return loaderValue(LOADER_KIND.REQUIRE);
    if (expr.text === "createRequire") {
      return loaderValue(LOADER_KIND.CREATE_REQUIRE, loaderValue(LOADER_KIND.REQUIRE));
    }
    if (expr.text === "module") return MODULE_VALUE;
    if (expr.text === "globalThis") return GLOBAL_VALUE;
    return null;
  }
  if (ts.isPropertyAccessExpression(expr)) {
    const objectValue = evaluateExpression(expr.expression, ctx);
    return resolvePropertyValue(objectValue, expr.name.text);
  }
  if (ts.isElementAccessExpression(expr)) {
    const objectValue = evaluateExpression(expr.expression, ctx);
    const keyValues = stringValuesOf(evaluateExpression(expr.argumentExpression, ctx));
    const key = keyValues && keyValues.length === 1 ? keyValues[0] : null;
    return resolvePropertyValue(objectValue, key);
  }
  if (ts.isCallExpression(expr)) {
    if (expr.expression.kind === ts.SyntaxKind.ImportKeyword) return null;
    const calleeValue = evaluateExpression(expr.expression, ctx);
    if (!calleeValue) return null;
    if (calleeValue.type === "loader") return calleeValue.callResult ?? null;
    if (calleeValue.type === "function") return calleeValue.returns ?? null;
    if (calleeValue.type === "module") return loaderValue(LOADER_KIND.REQUIRE);
    return null;
  }
  if (ts.isObjectLiteralExpression(expr)) {
    const props = new Map();
    for (const property of expr.properties) {
      if (ts.isPropertyAssignment(property)) {
        const key = propertyKeyName(property.name, ctx);
        if (key !== null) props.set(key, evaluateExpression(property.initializer, ctx));
      } else if (ts.isShorthandPropertyAssignment(property)) {
        const key = property.name.text;
        const symbol = ctx.checker.getSymbolAtLocation(property.name);
        let value = null;
        if (symbol && symbol.declarations && symbol.declarations.length > 0) value = resolveSymbolValue(symbol, ctx);
        else if (key === "require") value = loaderValue(LOADER_KIND.REQUIRE);
        props.set(key, value);
      } else if (ts.isMethodDeclaration(property)) {
        const key = propertyKeyName(property.name, ctx);
        if (key !== null) {
          props.set(key, { type: "function", returns: evaluateFunctionReturns(property, ctx) });
        }
      } else if (ts.isSpreadAssignment(property)) {
        const spread = evaluateExpression(property.expression, ctx);
        if (spread && spread.type === "object") {
          for (const [key, value] of spread.props) props.set(key, value);
        }
      }
    }
    return { type: "object", props };
  }
  if (ts.isArrayLiteralExpression(expr)) {
    return { type: "array", items: expr.elements.map((element) => evaluateExpression(element, ctx)) };
  }
  if (
    ts.isArrowFunction(expr) ||
    ts.isFunctionExpression(expr) ||
    ts.isFunctionDeclaration(expr) ||
    ts.isMethodDeclaration(expr)
  ) {
    return { type: "function", returns: evaluateFunctionReturns(expr, ctx) };
  }
  return null;
}

function staticSpecifier(arg, ctx) {
  if (!arg) return null;
  const values = stringValuesOf(evaluateExpression(arg, ctx));
  return values && values.length === 1 ? values[0] : null;
}

function isAliasLoaderCallee(callee, ctx) {
  const unwrapped = unwrapExpression(callee);
  if (!unwrapped || !ts.isIdentifier(unwrapped)) return false;
  if (unwrapped.text === "require" || unwrapped.text === "createRequire") {
    const symbol = ctx.checker.getSymbolAtLocation(unwrapped);
    if (!symbol || !symbol.declarations || symbol.declarations.length === 0) return false;
  }
  return true;
}

function loaderCallReason(callee, kind, aliasCall, detail) {
  let base;
  if (kind === LOADER_KIND.REQUIRE) base = aliasCall ? "require alias call" : "require()";
  else if (kind === LOADER_KIND.REQUIRE_RESOLVE) base = "require.resolve()";
  else if (kind === LOADER_KIND.REQUIRE_INDIRECT) {
    base = "require indirect call (call/apply/bind/[...]/alias)";
  } else base = "createRequire()";
  return `${base} is not allowed — ${detail} — import the Solid Glass barrel statically`;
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
    const checkStringValue = (node, value) => {
      for (const text of value.values) {
        checkStyle(node, text);
        reportString(node, text);
      }
    };

    function visit(node) {
      if (ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) {
        const specifier = node.moduleSpecifier;
        if (specifier && (ts.isNoSubstitutionTemplateLiteral(specifier) || ts.isTemplateExpression(specifier))) {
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
        const value = evaluateExpression(node, ctx);
        if (value && value.type === "strings") checkStringValue(node, value);
      } else if (
        ts.isBinaryExpression(node) ||
        ts.isConditionalExpression(node) ||
        ts.isObjectLiteralExpression(node) ||
        ts.isArrayLiteralExpression(node)
      ) {
        const value = evaluateExpression(node, ctx);
        if (value && value.type === "strings") checkStringValue(node, value);
      }

      if (ts.isCallExpression(node)) {
        const callee = node.expression;
        if (callee.kind === ts.SyntaxKind.ImportKeyword) {
          const arg = node.arguments[0];
          const specifier = arg ? staticSpecifier(arg, ctx) : null;
          if (!arg || specifier === null) {
            add(
              node,
              "dynamic import() with a non-constant specifier is rejected (fail closed) — import the Solid Glass barrel statically",
            );
          } else if (!isAllowedLocalLoaderSpecifier(file, specifier, appDir, vendorSgAbs)) {
            add(
              node,
              `dynamic import() targeting "${specifier}" is not allowed — import the Solid Glass barrel statically`,
            );
          }
        } else {
          const calleeValue = evaluateExpression(callee, ctx);
          if (calleeValue && calleeValue.type === "module") {
            add(
              node,
              "module namespace/default import call is not allowed — import the Solid Glass barrel statically",
            );
          } else if (calleeValue && calleeValue.type === "loader") {
            const kind = calleeValue.loader;
            const aliasCall = isAliasLoaderCallee(callee, ctx);
            if (kind === LOADER_KIND.CREATE_REQUIRE) {
              add(node, loaderCallReason(callee, kind, aliasCall, "creating module loaders is not allowed"));
            } else if (kind === LOADER_KIND.REQUIRE_INDIRECT) {
              add(node, loaderCallReason(callee, kind, aliasCall, "indirect loader calls are not allowed"));
            } else {
              const arg = node.arguments[0];
              const specifier = arg ? staticSpecifier(arg, ctx) : null;
              if (!arg || specifier === null) {
                add(
                  node,
                  loaderCallReason(
                    callee,
                    kind,
                    aliasCall,
                    "non-constant specifier is rejected (fail closed)",
                  ),
                );
              } else if (!isAllowedLocalLoaderSpecifier(file, specifier, appDir, vendorSgAbs)) {
                add(node, loaderCallReason(callee, kind, aliasCall, `targeting "${specifier}" is not allowed`));
              }
            }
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
      "const holder = { require: (value) => value };",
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
    [
      'import { Badge } from "./solid-glass";',
      "export const ok = <View class=\"text-[13px] border-[1.5px]\">Don't</View>;",
      'export const cleanConcat = <View class={"text-[13px]" + ""} />;',
      'export const cleanTemplate = <View class={`text-[13px]${""}`} />;',
    ].join("\n"),
  );
  write(
    path.join(ui, "good-local-require.ts"),
    'const require = (value) => value;\nexport const x = require("./not-vendor");',
  );
  write(
    path.join(ui, "good-shadowed-alias.ts"),
    'const load = require;\nexport function f() {\n  const load = (value) => value;\n  return load("./not-vendor");\n}\nexport const x = f();',
  );
  write(
    path.join(ui, "good-static-loader.ts"),
    [
      'export const a = require("./local-helper");',
      'export const b = require.resolve("./local-helper");',
      'export const c = import("./local-helper");',
    ].join("\n"),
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
    "bad-create-require.ts": `import { createRequire } from "node:module";\nconst req = createRequire(import.meta.url);\nexport const bad = req("${VENDOR_REL}/ui");`,
    "bad-namespace-create-require.ts":
      'import * as nodeModule from "node:module";\nconst req = nodeModule.createRequire(import.meta.url);\ndeclare const target: string;\nexport const bad = req(target);',
    "bad-default-create-require.ts":
      'import nodeModule from "node:module";\nconst req = nodeModule.createRequire(import.meta.url);\ndeclare const target: string;\nexport const bad = req(target);',
    "bad-module-element-create-require.ts":
      'const req = module["createRequire"](import.meta.url);\ndeclare const target: string;\nexport const bad = req(target);',
    "bad-destructure-module-require.ts":
      "const { require: r } = module;\ndeclare const target: string;\nexport const bad = r(target);",
    "bad-destructure-require-resolve.ts":
      "const { resolve } = require;\ndeclare const target: string;\nexport const bad = resolve(target);",
    "bad-object-alias-require.ts":
      "const o = { r: require };\ndeclare const target: string;\nexport const bad = o.r(target);",
    "bad-return-alias-require.ts":
      "const get = () => require;\ndeclare const target: string;\nexport const bad = get()(target);",
    "bad-object-method-require.ts":
      "const o = { r() { return require; } };\ndeclare const target: string;\nexport const bad = o.r()(target);",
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
  expect(
    "namespace import createRequire non-constant",
    (v) => v.file.endsWith("bad-namespace-create-require.ts") && v.reason.includes("non-constant specifier"),
  );
  expect(
    "default import createRequire non-constant",
    (v) => v.file.endsWith("bad-default-create-require.ts") && v.reason.includes("non-constant specifier"),
  );
  expect(
    "module['createRequire'] non-constant",
    (v) => v.file.endsWith("bad-module-element-create-require.ts") && v.reason.includes("non-constant specifier"),
  );
  expect(
    "destructured module.require non-constant",
    (v) => v.file.endsWith("bad-destructure-module-require.ts") && v.reason.includes("non-constant specifier"),
  );
  expect(
    "destructured require.resolve non-constant",
    (v) => v.file.endsWith("bad-destructure-require-resolve.ts") && v.reason.includes("non-constant specifier"),
  );
  expect(
    "object alias require non-constant",
    (v) => v.file.endsWith("bad-object-alias-require.ts") && v.reason.includes("non-constant specifier"),
  );
  expect(
    "returned require alias non-constant",
    (v) => v.file.endsWith("bad-return-alias-require.ts") && v.reason.includes("non-constant specifier"),
  );
  expect(
    "object method require alias non-constant",
    (v) => v.file.endsWith("bad-object-method-require.ts") && v.reason.includes("non-constant specifier"),
  );
  expect(
    "globalThis.require non-constant",
    (v) => v.file.endsWith("bad-global-this-require.ts") && v.reason.includes("non-constant specifier"),
  );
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
  expect(
    "binary concat style",
    (v) => v.file.endsWith("bad-style-concat.tsx") && v.reason.includes("bg-red-500"),
  );
  expect(
    "template concat style",
    (v) => v.file.endsWith("bad-style-template.tsx") && v.reason.includes("bg-red-500"),
  );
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
    "solid-glass-imports: self-test PASS — TypeScript Program + TypeChecker: vendor/nsh-base constant string/template/concat reach, import/export/import()/require/module.require/require.resolve/require.call/require?./require[...]/require.bind/createRequire/namespace+default+destructuring+object+return+globalThis aliases, template interpolation and regex/JSX edge cases, App.ts/src vendor/src third_party/src hidden, named/arbitrary compound colour+gradient+shadow and concat/template/conditional styles, barrel drift are rejected; clean twin (incl. holder.require/obj.require/shadowed local require/static local loader/text-[13px] concat) passes",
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
