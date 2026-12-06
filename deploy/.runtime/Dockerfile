ARG BASE_IMAGE=node:22-alpine
FROM ${BASE_IMAGE}
WORKDIR /app
ENV NODE_ENV=production PORT=18080 DATA_DIR=/data npm_config_manage_package_manager_versions=false
COPY app/ ./
RUN mkdir -p /data && chown -R node:node /data
USER node
EXPOSE 18080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD node -e "fetch('http://127.0.0.1:'+(process.env.PORT||18080)+'/api/health').then(r=>process.exit(r.ok?0:1)).catch(()=>process.exit(1))"
CMD ["node", "dist/cli.js"]
