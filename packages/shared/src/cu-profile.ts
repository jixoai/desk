/**
 * App Capability Profile：按应用声明观测链与动作链。
 *
 * 本模块只做三件事：schema 校验、匹配、解析。任何 Provider 的探测/调用都
 * 不在这里发生，因此「default 不启用 UIA」既由校验保证，也不会被匹配路径
 * 隐式绕过。运行期动作后端见后续 change 任务。
 */

export const CU_PROFILE_SCHEMA_VERSION = 1;

/** 观测 Provider。像素是默认兜底，CDP/UIA 必须由具体应用显式启用。 */
export const CU_OBSERVE_PROVIDERS = ['pixel', 'cdp', 'uia'] as const;
export type CuObserveProvider = (typeof CU_OBSERVE_PROVIDERS)[number];

/** 动作后端。uia_pattern 依赖同一 Profile 显式启用 UIA 观测。 */
export const CU_ACTION_BACKENDS = ['desk_input', 'desk_macro', 'uia_pattern', 'cdp'] as const;
export type CuActionBackend = (typeof CU_ACTION_BACKENDS)[number];

/** 动作失败分类；Profile fallback 按这些分类声明回退。 */
export const CU_ACTION_ERRORS = [
  'element_missing',
  'uia_blocked',
  'cdp_unavailable',
  'input_denied',
  'verification_failed',
  'timeout',
  'unsupported',
  'user_takeover',
  'cancelled',
] as const;
export type CuActionError = (typeof CU_ACTION_ERRORS)[number];

export interface CuProfileConstraints {
  /** 目标窗口必须在前台才允许动作。 */
  foregroundOnly?: boolean;
  /** 执行时对目标窗口做遮罩。 */
  maskWindow?: boolean;
  /** 用户输入时暂停任务。 */
  pauseOnUserInput?: boolean;
}

export interface CuProfileFallback {
  /** 触发回退的错误分类；省略表示所有可回退错误。 */
  on?: CuActionError[];
  observe?: CuObserveProvider[];
  act?: CuActionBackend[];
}

/**
 * 匹配条件。所有出现的条件组必须同时命中（AND）；同一字段内的多个值
 * 是 OR。exe 与 process 是同一组「进程身份」的别名。
 */
export interface CuProfileMatch {
  exe?: string | string[];
  process?: string | string[];
  windowClass?: string | string[];
  windowTitle?: string | string[];
  url?: string | string[];
  domain?: string | string[];
}

export interface CuAppProfileDraft {
  /** 稳定标识，用于更新/删除与 trace。 */
  id: string;
  match: CuProfileMatch;
  observe: CuObserveProvider[];
  act: CuActionBackend[];
  constraints?: CuProfileConstraints;
  fallback?: CuProfileFallback;
}

export interface CuAppProfile extends CuAppProfileDraft {
  /** 同一 id 单调递增；回滚也生成新版本，避免 trace 里的版本号复用。 */
  version: number;
  updatedAt: number;
  updatedBy: string;
}

export interface CuDefaultProfileDraft {
  observe: CuObserveProvider[];
  act: CuActionBackend[];
  constraints?: CuProfileConstraints;
  fallback?: CuProfileFallback;
}

export interface CuDefaultProfile extends CuDefaultProfileDraft {
  version: number;
  updatedAt: number;
  updatedBy: string;
}

export interface CuProfileDocument {
  schemaVersion: typeof CU_PROFILE_SCHEMA_VERSION;
  /** 文档修订号；每次成功写入 +1，用于乐观并发与回滚定位。 */
  revision: number;
  /** 未命中任何具体 Profile 时使用；固定像素 + Desk 键鼠/宏，不含 UIA/CDP。 */
  default: CuDefaultProfile;
  apps: CuAppProfile[];
}

/** 运行时窗口/浏览器目标；只用于匹配，不触发任何 Provider。 */
export interface CuWindowTarget {
  exe?: string | null;
  process?: string | null;
  windowClass?: string | null;
  windowTitle?: string | null;
  url?: string | null;
  domain?: string | null;
}

export const CU_PROFILE_MATCH_TIERS = {
  default: 0,
  process: 10,
  window: 20,
  url: 30,
} as const;
export type CuProfileMatchTier = (typeof CU_PROFILE_MATCH_TIERS)[keyof typeof CU_PROFILE_MATCH_TIERS];

export interface CuMatchScore {
  tier: CuProfileMatchTier;
  /** 出现且命中的条件字段数；同 tier 下更具体的 Profile 优先。 */
  specificity: number;
}

export interface CuProfileResolution {
  kind: 'app' | 'default';
  /** 应用 Profile id，或 `default`。 */
  id: string;
  version: number;
  tier: CuProfileMatchTier;
  specificity: number;
  documentRevision: number;
  profile: CuAppProfile | CuDefaultProfile;
}

export interface CuProfileValidationIssue {
  path: string;
  message: string;
}

/** 可读的校验失败；issues 保留精确路径，message 适合直接返回给 API 调用方。 */
export class CuProfileValidationError extends Error {
  readonly code = 'invalid_profile';
  readonly issues: readonly CuProfileValidationIssue[];

  constructor(issues: readonly CuProfileValidationIssue[]) {
    super(formatCuProfileValidationIssues(issues));
    this.name = 'CuProfileValidationError';
    this.issues = Object.freeze(issues.map((issue) => Object.freeze({ ...issue })));
  }
}

export function formatCuProfileValidationIssues(issues: readonly CuProfileValidationIssue[]): string {
  const lines = issues.map((issue) => `- ${issue.path}: ${issue.message}`);
  return [`Profile 校验失败（${issues.length} 处）：`, ...lines].join('\n');
}

type Issues = CuProfileValidationIssue[];

const APP_DRAFT_KEYS = ['id', 'match', 'observe', 'act', 'constraints', 'fallback'] as const;
const APP_STORED_KEYS = [...APP_DRAFT_KEYS, 'version', 'updatedAt', 'updatedBy'] as const;
const DEFAULT_DRAFT_KEYS = ['observe', 'act', 'constraints', 'fallback'] as const;
const DEFAULT_STORED_KEYS = [...DEFAULT_DRAFT_KEYS, 'version', 'updatedAt', 'updatedBy'] as const;
const DOCUMENT_KEYS = ['schemaVersion', 'revision', 'default', 'apps'] as const;
const MATCH_KEYS = ['exe', 'process', 'windowClass', 'windowTitle', 'url', 'domain'] as const;
const CONSTRAINT_KEYS = ['foregroundOnly', 'maskWindow', 'pauseOnUserInput'] as const;
const FALLBACK_KEYS = ['on', 'observe', 'act'] as const;

const PROFILE_ID_PATTERN = /^[a-z0-9][a-z0-9._-]{0,63}$/;
const RESERVED_PROFILE_IDS = new Set(['default']);
const DEFAULT_OBSERVE_CHAIN: readonly CuObserveProvider[] = ['pixel'];
const DEFAULT_ACT_CHAIN: readonly CuActionBackend[] = ['desk_input', 'desk_macro'];

export function isValidCuProfileId(value: string): boolean {
  return PROFILE_ID_PATTERN.test(value) && !RESERVED_PROFILE_IDS.has(value);
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function push(issues: Issues, path: string, message: string): void {
  issues.push({ path, message });
}

function checkKnownKeys(
  value: Record<string, unknown>,
  path: string,
  allowed: readonly string[],
  issues: Issues,
): void {
  for (const key of Object.keys(value)) {
    if (!allowed.includes(key)) {
      push(
        issues,
        path ? `${path}.${key}` : key,
        `未知字段 "${key}"；允许字段：${allowed.join('、')}`,
      );
    }
  }
}

function readStringList(
  value: unknown,
  path: string,
  issues: Issues,
  required: boolean,
): string[] | undefined {
  if (value === undefined) {
    if (required) push(issues, path, '必填');
    return undefined;
  }
  const list = typeof value === 'string' ? [value] : Array.isArray(value) ? value : null;
  if (list === null) {
    push(issues, path, '必须是字符串或非空字符串数组');
    return undefined;
  }
  if (list.length === 0) {
    push(issues, path, '不能为空');
    return undefined;
  }

  const out: string[] = [];
  const seen = new Set<string>();
  for (let i = 0; i < list.length; i++) {
    const item = list[i];
    if (typeof item !== 'string') {
      push(issues, `${path}[${i}]`, '必须是字符串');
      continue;
    }
    if (!item.trim()) {
      push(issues, `${path}[${i}]`, '必须是非空字符串');
      continue;
    }
    if (item !== item.trim()) {
      push(issues, `${path}[${i}]`, '不能包含首尾空白');
      continue;
    }
    if (seen.has(item)) {
      push(issues, `${path}[${i}]`, `重复的取值 "${item}"`);
      continue;
    }
    seen.add(item);
    out.push(item);
  }
  return out;
}

function readChain<T extends string>(
  value: unknown,
  path: string,
  allowed: readonly T[],
  issues: Issues,
  label: string,
): T[] | undefined {
  const list = readStringList(value, path, issues, true);
  if (!list) return undefined;
  const out: T[] = [];
  const seen = new Set<string>();
  for (let i = 0; i < list.length; i++) {
    const item = list[i]!;
    if (seen.has(item)) {
      push(issues, `${path}[${i}]`, `重复的${label} "${item}"`);
      continue;
    }
    if (!allowed.includes(item as T)) {
      push(issues, `${path}[${i}]`, `未知${label} "${item}"；允许：${allowed.join('、')}`);
      continue;
    }
    seen.add(item);
    out.push(item as T);
  }
  return out;
}

function sameSequence(values: readonly string[], expected: readonly string[]): boolean {
  return values.length === expected.length && values.every((value, i) => value === expected[i]);
}

function readBoolean(value: unknown, path: string, issues: Issues): boolean | undefined {
  if (value === undefined) return undefined;
  if (typeof value !== 'boolean') {
    push(issues, path, '必须是布尔值');
    return undefined;
  }
  return value;
}

function parseMatch(value: unknown, path: string, issues: Issues): CuProfileMatch | undefined {
  if (!isRecord(value)) {
    push(issues, path, 'match 必须是对象');
    return undefined;
  }
  checkKnownKeys(value, path, MATCH_KEYS, issues);

  const out: CuProfileMatch = {};
  let populated = 0;
  for (const key of MATCH_KEYS) {
    if (value[key] === undefined) continue;
    const list = readStringList(value[key], `${path}.${key}`, issues, true);
    if (list && list.length > 0) {
      out[key] = list;
      populated += 1;
    }
  }
  if (populated === 0) {
    push(issues, path, 'match 至少要包含 exe/process、windowClass/windowTitle、url/domain 中的一项');
  }
  return out;
}

function parseConstraints(
  value: unknown,
  path: string,
  issues: Issues,
): CuProfileConstraints | undefined {
  if (value === undefined) return undefined;
  if (!isRecord(value)) {
    push(issues, path, 'constraints 必须是对象');
    return undefined;
  }
  checkKnownKeys(value, path, CONSTRAINT_KEYS, issues);

  const out: CuProfileConstraints = {};
  for (const key of CONSTRAINT_KEYS) {
    const flag = readBoolean(value[key], `${path}.${key}`, issues);
    if (flag !== undefined) out[key] = flag;
  }
  return out;
}

function parseFallback(
  value: unknown,
  path: string,
  issues: Issues,
  uiaEnabled: boolean,
  defaultProfile: boolean,
): CuProfileFallback | undefined {
  if (value === undefined) return undefined;
  if (!isRecord(value)) {
    push(issues, path, 'fallback 必须是对象');
    return undefined;
  }
  checkKnownKeys(value, path, FALLBACK_KEYS, issues);

  const out: CuProfileFallback = {};
  let hasChain = false;

  if (value.on !== undefined) {
    const on = readChain(value.on, `${path}.on`, CU_ACTION_ERRORS, issues, '错误分类');
    if (on) out.on = on;
  }

  if (value.observe !== undefined) {
    const observe = readChain(value.observe, `${path}.observe`, CU_OBSERVE_PROVIDERS, issues, '观测 Provider');
    if (observe) {
      if (defaultProfile && observe.some((provider) => !DEFAULT_OBSERVE_CHAIN.includes(provider))) {
        push(
          issues,
          `${path}.observe`,
          'default 回退链只允许像素观测，不能启用 CDP/UIA',
        );
      } else if (!uiaEnabled && observe.includes('uia')) {
        push(
          issues,
          `${path}.observe`,
          'fallback 引用了 uia，但该 Profile 的 observe 链未启用 uia',
        );
      }
      out.observe = observe;
      hasChain = true;
    }
  }

  if (value.act !== undefined) {
    const act = readChain(value.act, `${path}.act`, CU_ACTION_BACKENDS, issues, '动作后端');
    if (act) {
      if (defaultProfile && act.some((backend) => !DEFAULT_ACT_CHAIN.includes(backend))) {
        push(
          issues,
          `${path}.act`,
          'default 回退链只允许 desk_input/desk_macro，不能启用 UIA/CDP',
        );
      } else if (!uiaEnabled && act.includes('uia_pattern')) {
        push(
          issues,
          `${path}.act`,
          'fallback 引用了 uia_pattern，但该 Profile 的 observe 链未启用 uia',
        );
      }
      out.act = act;
      hasChain = true;
    }
  }

  if (!hasChain) {
    push(issues, path, 'fallback 至少要提供 observe 或 act 之一');
  }
  return out;
}

function readMetadata(
  value: Record<string, unknown>,
  path: string,
  issues: Issues,
): { version: number; updatedAt: number; updatedBy: string } | undefined {
  let ok = true;

  const version = value.version;
  if (typeof version !== 'number' || !Number.isInteger(version) || version < 1) {
    push(issues, `${path}.version`, '必须是大于等于 1 的整数');
    ok = false;
  }

  const updatedAt = value.updatedAt;
  if (typeof updatedAt !== 'number' || !Number.isFinite(updatedAt) || updatedAt < 0) {
    push(issues, `${path}.updatedAt`, '必须是大于等于 0 的时间戳');
    ok = false;
  }

  const updatedBy = value.updatedBy;
  if (typeof updatedBy !== 'string' || !updatedBy.trim()) {
    push(issues, `${path}.updatedBy`, '必须是非空字符串');
    ok = false;
  }

  if (!ok) return undefined;
  return {
    version: version as number,
    updatedAt: updatedAt as number,
    updatedBy: (updatedBy as string).trim(),
  };
}

function parseDefaultProfile(
  value: unknown,
  path: string,
  issues: Issues,
  stored: boolean,
): CuDefaultProfile | CuDefaultProfileDraft | undefined {
  if (!isRecord(value)) {
    push(issues, path, 'default 必须是对象');
    return undefined;
  }
  checkKnownKeys(value, path, stored ? DEFAULT_STORED_KEYS : DEFAULT_DRAFT_KEYS, issues);

  const observe = readChain(value.observe, `${path}.observe`, CU_OBSERVE_PROVIDERS, issues, '观测 Provider');
  if (observe && !sameSequence(observe, DEFAULT_OBSERVE_CHAIN)) {
    push(
      issues,
      `${path}.observe`,
      `default 只允许像素观测（${DEFAULT_OBSERVE_CHAIN.join('、')}），不能启用 UIA/CDP`,
    );
  }
  const act = readChain(value.act, `${path}.act`, CU_ACTION_BACKENDS, issues, '动作后端');
  if (act && !sameSequence(act, DEFAULT_ACT_CHAIN)) {
    push(
      issues,
      `${path}.act`,
      `default 只允许 ${DEFAULT_ACT_CHAIN.join('/')} 动作，不能启用 UIA/CDP`,
    );
  }

  const constraints = parseConstraints(value.constraints, `${path}.constraints`, issues);
  const fallback = parseFallback(value.fallback, `${path}.fallback`, issues, false, true);

  if (stored) {
    const metadata = readMetadata(value, path, issues);
    if (!observe || !act || !metadata) return undefined;
    return {
      observe,
      act,
      ...(constraints ? { constraints } : {}),
      ...(fallback ? { fallback } : {}),
      ...metadata,
    };
  }

  if (!observe || !act) return undefined;
  return {
    observe,
    act,
    ...(constraints ? { constraints } : {}),
    ...(fallback ? { fallback } : {}),
  };
}

function parseAppProfile(
  value: unknown,
  path: string,
  issues: Issues,
  stored: boolean,
): CuAppProfile | CuAppProfileDraft | undefined {
  if (!isRecord(value)) {
    push(issues, path, '应用 Profile 必须是对象');
    return undefined;
  }
  checkKnownKeys(value, path, stored ? APP_STORED_KEYS : APP_DRAFT_KEYS, issues);

  const id = value.id;
  let validId = false;
  if (typeof id !== 'string' || !id.trim()) {
    push(issues, `${path}.id`, '必填且必须是非空字符串');
  } else if (id !== id.trim()) {
    push(issues, `${path}.id`, '不能包含首尾空白');
  } else if (RESERVED_PROFILE_IDS.has(id)) {
    push(issues, `${path}.id`, `"${id}" 是保留 id，不能用于应用 Profile`);
  } else if (!PROFILE_ID_PATTERN.test(id)) {
    push(issues, `${path}.id`, '只能使用小写字母、数字、点、下划线和连字符，且以字母或数字开头（最长 64）');
  } else {
    validId = true;
  }

  const match = parseMatch(value.match, `${path}.match`, issues);
  const observe = readChain(value.observe, `${path}.observe`, CU_OBSERVE_PROVIDERS, issues, '观测 Provider');
  const act = readChain(value.act, `${path}.act`, CU_ACTION_BACKENDS, issues, '动作后端');
  const constraints = parseConstraints(value.constraints, `${path}.constraints`, issues);
  const uiaEnabled = observe?.includes('uia') ?? false;
  const fallback = parseFallback(value.fallback, `${path}.fallback`, issues, uiaEnabled, false);

  if (act?.includes('uia_pattern') && !uiaEnabled) {
    push(
      issues,
      `${path}.act`,
      'act 链包含 uia_pattern，但 observe 链未启用 uia；UIA 必须由该 Profile 显式启用',
    );
  }

  if (stored) {
    const metadata = readMetadata(value, path, issues);
    if (!validId || !match || !observe || !act || !metadata) return undefined;
    return {
      id: id as string,
      match,
      observe,
      act,
      ...(constraints ? { constraints } : {}),
      ...(fallback ? { fallback } : {}),
      ...metadata,
    };
  }

  if (!validId || !match || !observe || !act) return undefined;
  return {
    id: id as string,
    match,
    observe,
    act,
    ...(constraints ? { constraints } : {}),
    ...(fallback ? { fallback } : {}),
  };
}

function parseDocumentInto(input: unknown, path: string, issues: Issues): CuProfileDocument | undefined {
  if (!isRecord(input)) {
    push(issues, path, 'Profile 文档必须是对象');
    return undefined;
  }
  checkKnownKeys(input, path, DOCUMENT_KEYS, issues);

  if (input.schemaVersion !== CU_PROFILE_SCHEMA_VERSION) {
    push(issues, `${path}.schemaVersion`, `必须为 ${CU_PROFILE_SCHEMA_VERSION}`);
  }
  const revision = input.revision;
  if (typeof revision !== 'number' || !Number.isInteger(revision) || revision < 0) {
    push(issues, `${path}.revision`, '必须是大于等于 0 的整数');
  }

  const defaultProfile = parseDefaultProfile(input.default, `${path}.default`, issues, true);

  const apps: CuAppProfile[] = [];
  const ids = new Set<string>();
  if (!Array.isArray(input.apps)) {
    push(issues, `${path}.apps`, '必须是数组');
  } else {
    for (let i = 0; i < input.apps.length; i++) {
      const appPath = `${path}.apps[${i}]`;
      const parsed = parseAppProfile(input.apps[i], appPath, issues, true);
      if (!parsed) continue;
      if (ids.has(parsed.id)) {
        push(issues, `${appPath}.id`, `重复的 Profile id "${parsed.id}"`);
        continue;
      }
      ids.add(parsed.id);
      apps.push(parsed as CuAppProfile);
    }
  }

  if (!defaultProfile || typeof revision !== 'number') return undefined;
  return {
    schemaVersion: CU_PROFILE_SCHEMA_VERSION,
    revision,
    default: defaultProfile as CuDefaultProfile,
    apps,
  };
}

/** 返回全部校验问题，不抛异常；用于 API 预检/设置面提示。 */
export function validateCuProfileDocument(input: unknown): readonly CuProfileValidationIssue[] {
  const issues: Issues = [];
  parseDocumentInto(input, 'document', issues);
  return Object.freeze(issues.map((issue) => Object.freeze({ ...issue })));
}

/** 校验并返回规范化后的文档（match 值统一为数组）。 */
export function parseCuProfileDocument(input: unknown): CuProfileDocument {
  const issues: Issues = [];
  const document = parseDocumentInto(input, 'document', issues);
  if (issues.length > 0 || !document) throw new CuProfileValidationError(issues);
  return document;
}

export function parseCuAppProfileDraft(input: unknown, path = 'profile'): CuAppProfileDraft {
  const issues: Issues = [];
  const profile = parseAppProfile(input, path, issues, false);
  if (issues.length > 0 || !profile) throw new CuProfileValidationError(issues);
  return profile as CuAppProfileDraft;
}

export function parseCuDefaultProfileDraft(input: unknown, path = 'default'): CuDefaultProfileDraft {
  const issues: Issues = [];
  const profile = parseDefaultProfile(input, path, issues, false);
  if (issues.length > 0 || !profile) throw new CuProfileValidationError(issues);
  return profile as CuDefaultProfileDraft;
}

export interface CreateCuProfileDocumentOptions {
  now?: number;
  updatedBy?: string;
}

/** 初始文档：default 固定像素 + Desk 键鼠/宏，应用列表为空。 */
export function createDefaultCuProfileDocument(
  options: CreateCuProfileDocumentOptions = {},
): CuProfileDocument {
  const now = options.now ?? Date.now();
  return {
    schemaVersion: CU_PROFILE_SCHEMA_VERSION,
    revision: 0,
    default: {
      version: 1,
      observe: [...DEFAULT_OBSERVE_CHAIN],
      act: [...DEFAULT_ACT_CHAIN],
      updatedAt: now,
      updatedBy: options.updatedBy ?? 'system',
    },
    apps: [],
  };
}

function asList(value: string | string[] | undefined): string[] {
  if (value === undefined) return [];
  return Array.isArray(value) ? value : [value];
}

function processIdentity(value: string): string {
  const base = value.split(/[\\/]/).pop() ?? value;
  return base.trim().toLowerCase();
}

function globToRegExp(pattern: string): RegExp {
  const escaped = pattern.replace(/[.+?^${}()|[\]\\]/g, '\\$&').replace(/\*/g, '.*');
  return new RegExp(`^${escaped}$`, 'i');
}

function globMatch(pattern: string, value: string): boolean {
  return globToRegExp(pattern.trim()).test(value);
}

function hostnameFromUrl(url: string | null | undefined): string | null {
  if (!url) return null;
  try {
    return new URL(url).hostname.toLowerCase();
  } catch {
    return null;
  }
}

function targetHostname(target: CuWindowTarget): string | null {
  if (target.domain?.trim()) {
    return target.domain.trim().toLowerCase().replace(/^\./, '');
  }
  return hostnameFromUrl(target.url);
}

function domainMatch(pattern: string, hostname: string): boolean {
  const normalized = pattern.trim().toLowerCase().replace(/^\./, '');
  if (normalized.includes('*')) return globMatch(normalized, hostname);
  return hostname === normalized || hostname.endsWith(`.${normalized}`);
}

/**
 * 匹配打分：条件组必须全部命中；tier 由最高优先级的已配置条件组决定。
 * 纯函数，不读取进程、不探测 UIA。
 */
export function scoreCuProfileMatch(
  match: CuProfileMatch,
  target: CuWindowTarget,
): CuMatchScore | null {
  let tier: CuProfileMatchTier = CU_PROFILE_MATCH_TIERS.default;
  let specificity = 0;

  const exePatterns = [...asList(match.exe), ...asList(match.process)];
  if (exePatterns.length > 0) {
    const identities = [target.exe, target.process]
      .filter((value): value is string => typeof value === 'string' && value.trim().length > 0)
      .map(processIdentity);
    if (identities.length === 0) return null;
    const matched = exePatterns.some((pattern) => {
      const wanted = processIdentity(pattern);
      return identities.includes(wanted);
    });
    if (!matched) return null;
    tier = Math.max(tier, CU_PROFILE_MATCH_TIERS.process) as CuProfileMatchTier;
    specificity += (asList(match.exe).length > 0 ? 1 : 0) + (asList(match.process).length > 0 ? 1 : 0);
  }

  const classPatterns = asList(match.windowClass);
  if (classPatterns.length > 0) {
    if (!target.windowClass) return null;
    const windowClass = target.windowClass.toLowerCase();
    if (!classPatterns.some((pattern) => pattern.toLowerCase() === windowClass)) return null;
    tier = Math.max(tier, CU_PROFILE_MATCH_TIERS.window) as CuProfileMatchTier;
    specificity += 1;
  }

  const titlePatterns = asList(match.windowTitle);
  if (titlePatterns.length > 0) {
    if (!target.windowTitle) return null;
    const title = target.windowTitle.toLowerCase();
    if (!titlePatterns.some((pattern) => title.includes(pattern.toLowerCase()))) return null;
    tier = Math.max(tier, CU_PROFILE_MATCH_TIERS.window) as CuProfileMatchTier;
    specificity += 1;
  }

  const urlPatterns = asList(match.url);
  if (urlPatterns.length > 0) {
    if (!target.url) return null;
    if (!urlPatterns.some((pattern) => globMatch(pattern, target.url!))) return null;
    tier = Math.max(tier, CU_PROFILE_MATCH_TIERS.url) as CuProfileMatchTier;
    specificity += 1;
  }

  const domainPatterns = asList(match.domain);
  if (domainPatterns.length > 0) {
    const hostname = targetHostname(target);
    if (!hostname) return null;
    if (!domainPatterns.some((pattern) => domainMatch(pattern, hostname))) return null;
    tier = Math.max(tier, CU_PROFILE_MATCH_TIERS.url) as CuProfileMatchTier;
    specificity += 1;
  }

  if (specificity === 0) return null;
  return { tier, specificity };
}

/**
 * 解析命中的 Profile：URL/domain > 窗口类/标题 > 进程/exe > default。
 * 同 tier 下条件更多者优先；仍相同则按声明顺序取先出现者。
 */
export function resolveCuProfile(
  document: CuProfileDocument,
  target: CuWindowTarget,
): CuProfileResolution {
  let bestIndex = -1;
  let bestScore: CuMatchScore | null = null;

  for (let i = 0; i < document.apps.length; i++) {
    const app = document.apps[i]!;
    const score = scoreCuProfileMatch(app.match, target);
    if (!score) continue;
    if (
      bestScore === null ||
      score.tier > bestScore.tier ||
      (score.tier === bestScore.tier && score.specificity > bestScore.specificity)
    ) {
      bestScore = score;
      bestIndex = i;
    }
  }

  if (bestScore && bestIndex >= 0) {
    const profile = document.apps[bestIndex]!;
    return {
      kind: 'app',
      id: profile.id,
      version: profile.version,
      tier: bestScore.tier,
      specificity: bestScore.specificity,
      documentRevision: document.revision,
      profile,
    };
  }

  return {
    kind: 'default',
    id: 'default',
    version: document.default.version,
    tier: CU_PROFILE_MATCH_TIERS.default,
    specificity: 0,
    documentRevision: document.revision,
    profile: document.default,
  };
}
