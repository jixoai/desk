import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  CU_PROFILE_MATCH_TIERS,
  CuProfileValidationError,
  createDefaultCuProfileDocument,
  parseCuAppProfileDraft,
  parseCuProfileDocument,
  resolveCuProfile,
  scoreCuProfileMatch,
  validateCuProfileDocument,
  type CuAppProfile,
  type CuProfileDocument,
} from './cu-profile.js';

const defaultProfile = {
  version: 1,
  observe: ['pixel'] as const,
  act: ['desk_input', 'desk_macro'] as const,
  updatedAt: 1,
  updatedBy: 'system',
};

function app(overrides: Record<string, unknown> = {}): CuAppProfile {
  return {
    id: 'wechat',
    match: { exe: 'WeChat.exe' },
    observe: ['pixel'],
    act: ['desk_input', 'desk_macro'],
    version: 1,
    updatedAt: 1,
    updatedBy: 'user',
    ...overrides,
  } as CuAppProfile;
}

function documentWith(apps: CuAppProfile[] = [], overrides: Record<string, unknown> = {}): CuProfileDocument {
  return {
    schemaVersion: 1,
    revision: 0,
    default: { ...defaultProfile, observe: [...defaultProfile.observe], act: [...defaultProfile.act] },
    apps,
    ...overrides,
  } as CuProfileDocument;
}

function expectInvalid(input: unknown, ...fragments: string[]): CuProfileValidationError {
  try {
    parseCuProfileDocument(input);
  } catch (error) {
    assert.ok(error instanceof CuProfileValidationError);
    assert.ok(error.code === 'invalid_profile');
    for (const fragment of fragments) {
      assert.match(error.message, new RegExp(fragment));
    }
    assert.ok(error.issues.length > 0);
    return error;
  }
  assert.fail('expected profile document to be rejected');
}

test('default document is valid and keeps UIA/CDP out of the default chains', () => {
  const document = createDefaultCuProfileDocument({ now: 42, updatedBy: 'tests' });
  const parsed = parseCuProfileDocument(document);
  assert.deepEqual(parsed.default.observe, ['pixel']);
  assert.deepEqual(parsed.default.act, ['desk_input', 'desk_macro']);
  assert.equal(parsed.default.version, 1);
  assert.equal(parsed.default.updatedAt, 42);
  assert.equal(parsed.default.updatedBy, 'tests');
  assert.equal(parsed.revision, 0);
  assert.deepEqual(parsed.apps, []);
});

test('match values are normalized to arrays without mutating the input', () => {
  const input = documentWith([app()]);
  const before = structuredClone(input);
  const parsed = parseCuProfileDocument(input);
  assert.deepEqual(parsed.apps[0]!.match.exe, ['WeChat.exe']);
  assert.deepEqual(input, before);

  const draft = parseCuAppProfileDraft({
    id: 'browser',
    match: { exe: 'msedge.exe', domain: 'example.com' },
    observe: ['cdp'],
    act: ['desk_input'],
  });
  assert.deepEqual(draft.match, { exe: ['msedge.exe'], domain: ['example.com'] });
});

test('missing match is rejected with a readable path', () => {
  const error = expectInvalid(documentWith([app({ match: undefined })]), 'match 必须是对象');
  assert.ok(error.issues.some((issue) => issue.path.endsWith('.match')));
});

test('empty match and unknown match fields are rejected', () => {
  expectInvalid(documentWith([app({ match: {} })]), 'match 至少要包含');
  expectInvalid(documentWith([app({ match: { executable: 'WeChat.exe' } })]), '未知字段 "executable"');
});

test('unknown observe provider and empty chains are rejected', () => {
  expectInvalid(documentWith([app({ observe: ['pixel', 'ocr'] })]), '未知观测 Provider "ocr"');
  expectInvalid(documentWith([app({ observe: [] })]), '不能为空');
  expectInvalid(documentWith([app({ act: [] })]), '不能为空');
});

test('duplicate ids and invalid ids are rejected', () => {
  expectInvalid(documentWith([app(), app()]), '重复的 Profile id "wechat"');
  expectInvalid(documentWith([app({ id: 'WeChat' })]), '小写字母');
  expectInvalid(documentWith([app({ id: 'wechat ', match: { exe: 'x' } })]), '首尾空白');
  expectInvalid(documentWith([app({ id: 'default', match: { exe: 'x' } })]), '保留 id');
});

test('uia_pattern requires uia observation on the same app profile', () => {
  expectInvalid(
    documentWith([app({ observe: ['pixel'], act: ['uia_pattern', 'desk_input'] })]),
    'uia_pattern',
    '未启用 uia',
  );

  const parsed = parseCuProfileDocument(
    documentWith([app({ observe: ['uia'], act: ['uia_pattern', 'desk_input'] })]),
  );
  assert.deepEqual(parsed.apps[0]!.observe, ['uia']);
  assert.deepEqual(parsed.apps[0]!.act, ['uia_pattern', 'desk_input']);
});

test('fallback chains cannot reference UIA unless the profile observes with UIA', () => {
  expectInvalid(
    documentWith([
      app({
        observe: ['pixel'],
        act: ['desk_input'],
        fallback: { on: ['element_missing'], act: ['uia_pattern'] },
      }),
    ]),
    'fallback',
    'uia_pattern',
  );

  const parsed = parseCuProfileDocument(
    documentWith([
      app({
        observe: ['uia'],
        act: ['uia_pattern'],
        fallback: { on: ['element_missing'], act: ['desk_input'] },
      }),
    ]),
  );
  assert.deepEqual(parsed.apps[0]!.fallback?.on, ['element_missing']);
});

test('default profile rejects UIA and CDP chains in primary and fallback', () => {
  expectInvalid(
    documentWith([], { default: { ...defaultProfile, observe: ['pixel', 'uia'] } }),
    'default 只允许像素观测',
  );
  expectInvalid(
    documentWith([], { default: { ...defaultProfile, act: ['uia_pattern'] } }),
    'default 只允许',
  );
  expectInvalid(
    documentWith([], { default: { ...defaultProfile, observe: ['cdp'] } }),
    'default 只允许像素观测',
  );
  expectInvalid(
    documentWith([], { default: { ...defaultProfile, fallback: { observe: ['uia'] } } }),
    'default 回退链只允许像素观测',
  );

  const parsed = parseCuProfileDocument(
    documentWith([], {
      default: { ...defaultProfile, fallback: { act: ['desk_macro'] } },
    }),
  );
  assert.deepEqual(parsed.default.fallback?.act, ['desk_macro']);
});

test('unknown constraints, fallback errors, and invalid metadata are rejected', () => {
  expectInvalid(documentWith([app({ constraints: { allowUia: true } })]), '未知字段 "allowUia"');
  expectInvalid(
    documentWith([app({ fallback: { on: ['made_up'], act: ['desk_input'] } })]),
    '未知错误分类 "made_up"',
  );
  expectInvalid(documentWith([app({ version: 0 })]), 'version');
  expectInvalid(documentWith([app({ updatedAt: -1 })]), 'updatedAt');
  expectInvalid(documentWith([app({ updatedBy: '' })]), 'updatedBy');
});

test('validateCuProfileDocument reports issues without throwing', () => {
  const issues = validateCuProfileDocument(documentWith([app({ observe: ['nope'] })]));
  assert.ok(issues.length > 0);
  assert.ok(issues.some((issue) => issue.path.endsWith('.observe[0]')));
});

test('exe/process matching is case-insensitive and ignores executable paths', () => {
  const document = documentWith([
    app({ match: { exe: 'C:\\Program Files\\Tencent\\WeChat\\WeChat.exe' } }),
  ]);
  const match = scoreCuProfileMatch(document.apps[0]!.match, {
    process: 'wechat.exe',
  });
  assert.deepEqual(match, { tier: CU_PROFILE_MATCH_TIERS.process, specificity: 1 });

  const viaProcessAlias = scoreCuProfileMatch(
    { process: 'WeChat.exe' },
    { exe: 'C:\\Program Files\\Tencent\\WeChat\\WeChat.exe' },
  );
  assert.deepEqual(viaProcessAlias, { tier: CU_PROFILE_MATCH_TIERS.process, specificity: 1 });
});

test('window class, title, URL, and domain matching', () => {
  assert.deepEqual(
    scoreCuProfileMatch({ windowClass: 'Chrome_WidgetWin_1' }, { windowClass: 'chrome_widgetwin_1' }),
    { tier: CU_PROFILE_MATCH_TIERS.window, specificity: 1 },
  );
  assert.deepEqual(
    scoreCuProfileMatch({ windowTitle: 'gmail' }, { windowTitle: 'Inbox - Gmail - Microsoft Edge' }),
    { tier: CU_PROFILE_MATCH_TIERS.window, specificity: 1 },
  );
  assert.deepEqual(
    scoreCuProfileMatch(
      { url: 'https://*.example.com/*' },
      { url: 'https://mail.example.com/inbox?x=1' },
    ),
    { tier: CU_PROFILE_MATCH_TIERS.url, specificity: 1 },
  );
  assert.deepEqual(
    scoreCuProfileMatch({ domain: 'example.com' }, { url: 'https://mail.example.com/inbox' }),
    { tier: CU_PROFILE_MATCH_TIERS.url, specificity: 1 },
  );
  assert.deepEqual(
    scoreCuProfileMatch({ domain: '*.example.com' }, { domain: 'a.b.example.com' }),
    { tier: CU_PROFILE_MATCH_TIERS.url, specificity: 1 },
  );
  assert.deepEqual(
    scoreCuProfileMatch({ domain: '.example.com' }, { domain: 'mail.example.com' }),
    { tier: CU_PROFILE_MATCH_TIERS.url, specificity: 1 },
  );

  assert.equal(scoreCuProfileMatch({ domain: 'example.com' }, { domain: 'notexample.com' }), null);
  assert.equal(scoreCuProfileMatch({ url: 'https://a.example.com/*' }, { url: 'https://b.example.com/' }), null);
});

test('conditions within one profile are ANDed', () => {
  const match = { exe: 'chrome.exe', windowTitle: 'Gmail' };
  assert.deepEqual(scoreCuProfileMatch(match, { exe: 'chrome.exe', windowTitle: 'Gmail - Inbox' }), {
    tier: CU_PROFILE_MATCH_TIERS.window,
    specificity: 2,
  });
  assert.equal(scoreCuProfileMatch(match, { exe: 'chrome.exe', windowTitle: 'Docs' }), null);
  assert.equal(scoreCuProfileMatch(match, { windowTitle: 'Gmail' }), null);
});

test('URL and window matches outrank process matches; default is the last resort', () => {
  const document = documentWith([
    app({ id: 'process-rule', match: { exe: 'chrome.exe' } }),
    app({ id: 'window-rule', match: { windowClass: 'Chrome_WidgetWin_1' } }),
    app({ id: 'url-rule', match: { domain: 'example.com' } }),
  ]);
  const target = {
    exe: 'chrome.exe',
    windowClass: 'Chrome_WidgetWin_1',
    url: 'https://mail.example.com/inbox',
  };

  const resolved = resolveCuProfile(document, target);
  assert.equal(resolved.kind, 'app');
  assert.equal(resolved.id, 'url-rule');

  const windowOnly = resolveCuProfile(document, {
    exe: 'chrome.exe',
    windowClass: 'Chrome_WidgetWin_1',
  });
  assert.equal(windowOnly.id, 'window-rule');

  const processOnly = resolveCuProfile(document, { exe: 'chrome.exe' });
  assert.equal(processOnly.id, 'process-rule');

  const unmatched = resolveCuProfile(document, { exe: 'notepad.exe' });
  assert.equal(unmatched.kind, 'default');
  assert.equal(unmatched.id, 'default');
  assert.deepEqual(unmatched.profile.observe, ['pixel']);
  assert.deepEqual(unmatched.profile.act, ['desk_input', 'desk_macro']);
});

test('more conditions win inside the same tier; declaration order breaks ties', () => {
  const document = documentWith([
    app({ id: 'generic', match: { exe: 'chrome.exe' } }),
    app({ id: 'specific', match: { exe: 'chrome.exe', process: 'chrome.exe' } }),
    app({ id: 'same-tier-later', match: { exe: 'chrome.exe', process: 'chrome.exe' } }),
  ]);
  const resolved = resolveCuProfile(document, { exe: 'chrome.exe' });
  assert.equal(resolved.id, 'specific');
  assert.equal(resolved.specificity, 2);
});

test('a pixel-only profile never resolves to UIA chains', () => {
  const document = documentWith([
    app({
      id: 'wechat',
      match: { exe: 'WeChat.exe' },
      observe: ['pixel'],
      act: ['desk_input', 'desk_macro'],
    }),
    app({
      id: 'word',
      match: { exe: 'WINWORD.EXE' },
      observe: ['uia'],
      act: ['uia_pattern', 'desk_input'],
    }),
  ]);

  const wechat = resolveCuProfile(document, { exe: 'WeChat.exe' });
  assert.deepEqual(wechat.profile.observe, ['pixel']);
  assert.ok(!wechat.profile.observe.includes('uia'));
  assert.ok(!wechat.profile.act.includes('uia_pattern'));

  const unmatched = resolveCuProfile(document, { exe: 'CanvasApp.exe' });
  assert.deepEqual(unmatched.profile.observe, ['pixel']);
  assert.ok(!unmatched.profile.act.includes('uia_pattern'));

  const word = resolveCuProfile(document, { exe: 'WINWORD.EXE' });
  assert.equal(word.id, 'word');
  assert.deepEqual(word.profile.observe, ['uia']);
});
