# Gaubee Devices relay —— 单阶段构建：装依赖、构建 web/shared/relay，直接运行。
# 国内服务器可用 --build-arg BASE_IMAGE=docker.m.daocloud.io/library/node:22-alpine 换镜像源。
ARG BASE_IMAGE=node:22-alpine
FROM ${BASE_IMAGE}

WORKDIR /app
# 关闭 pnpm 对 packageManager 字段的自我下载（镜像里已装好固定版本）
ENV npm_config_manage_package_manager_versions=false
RUN npm install -g pnpm@12.6.0 && npm cache clean --force

# 先拷贝清单，命中依赖缓存层
COPY pnpm-lock.yaml pnpm-workspace.yaml package.json .npmrc tsconfig.base.json ./
COPY packages/shared/package.json packages/shared/
COPY packages/agent/package.json packages/agent/
COPY packages/relay/package.json packages/relay/
COPY packages/web/package.json packages/web/
RUN pnpm install --frozen-lockfile

# 再拷贝源码并构建
COPY packages ./packages
RUN pnpm --filter @gaubee/devices-shared build \
 && pnpm --filter @gaubee/devices-web build \
 && pnpm --filter @gaubee/devices-relay build

RUN mkdir -p /data && chown -R node:node /data
ENV NODE_ENV=production PORT=18080 DATA_DIR=/data
USER node
EXPOSE 18080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD node -e "fetch('http://127.0.0.1:'+(process.env.PORT||18080)+'/api/health').then(r=>process.exit(r.ok?0:1)).catch(()=>process.exit(1))"
CMD ["node", "packages/relay/dist/cli.js"]
