#!/usr/bin/env node
import { existsSync, realpathSync } from 'node:fs';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { loadConfig } from './config.js';
import { createContext } from './context.js';
import { createRelay } from './server.js';
import { bold, createLogger, dim, green } from './log.js';

async function main(): Promise<void> {
  const config = loadConfig();
  const log = createLogger('relay');
  const ctx = createContext(config, log);
  const relay = createRelay(ctx, log);

  await new Promise<void>((resolve, reject) => {
    relay.server.once('error', reject);
    relay.server.listen(config.port, config.host, () => resolve());
  });

  log.info(`listening on ${config.host}:${config.port}`);
  log.info(`app     ${bold(config.appOrigin)}`);
  log.info(`viewers ${config.viewerScheme}://<slug>.${config.viewerDomain}${config.viewerPortSuffix}`);
  log.info(`web     ${config.webDir}`);
  log.info(`data    ${config.dataDir}`);
  log.info(dim(`devices: ${ctx.store.devices().length}`));

  const shutdown = () => {
    log.info('正在关闭…');
    void relay.close().then(() => process.exit(0)).catch(() => process.exit(1));
  };
  process.once('SIGINT', shutdown);
  process.once('SIGTERM', shutdown);
}

/** 同 agent：bin 是软链，必须 realpath 归一化后再判断是否直接执行。 */
function isMainEntry(): boolean {
  const arg = process.argv[1];
  if (!arg) return false;
  try {
    return realpathSync(arg) === realpathSync(fileURLToPath(import.meta.url));
  } catch {
    return false;
  }
}

if (isMainEntry()) {
  main().catch((error: unknown) => {
    console.error(`relay 启动失败: ${error instanceof Error ? error.message : String(error)}`);
    process.exit(1);
  });
}

export { main, green };