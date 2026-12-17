import assert from 'node:assert/strict';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { loadConfig, viewerHost } from '../dist/config.js';

function configFor(origin, extra = {}) {
  const dataDir = mkdtempSync(join(tmpdir(), 'desk-relay-config-'));
  try {
    const config = loadConfig({
      PORT: '18795',
      HOST: '127.0.0.1',
      APP_ORIGIN: origin,
      DATA_DIR: dataDir,
      ADMIN_PASSWORD: 'test-password',
      COOKIE_SECRET: 'test-cookie-secret-0000000000000000',
      ...extra,
    });
    return { viewerDomain: config.viewerDomain, viewer: viewerHost(config, 'device') };
  } finally {
    rmSync(dataDir, { recursive: true, force: true });
  }
}

test('loopback IP origins with ports use localhost viewer hosts', () => {
  assert.deepEqual(configFor('http://127.0.0.1:18795'), {
    viewerDomain: 'localhost', viewer: 'http://device.localhost:18795',
  });
  assert.deepEqual(configFor('http://[::1]:18795'), {
    viewerDomain: 'localhost', viewer: 'http://device.localhost:18795',
  });
});

test('localhost origins keep the localhost viewer domain with non-default ports', () => {
  assert.deepEqual(configFor('http://localhost:18795'), {
    viewerDomain: 'localhost', viewer: 'http://device.localhost:18795',
  });
});

test('public domains drop the console subdomain and preserve explicit overrides', () => {
  assert.deepEqual(configFor('https://desk.example.com'), {
    viewerDomain: 'example.com', viewer: 'https://device.example.com',
  });
  assert.deepEqual(configFor('https://desk.example.com', { VIEWER_DOMAIN: 'remote.example.net' }), {
    viewerDomain: 'remote.example.net', viewer: 'https://device.remote.example.net',
  });
});
