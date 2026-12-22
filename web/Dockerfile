# Build context: repository root (the API types are generated from api/openapi.yaml).
#   docker build -f web/Dockerfile .
FROM node:22-alpine AS build
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY api /src/api
# `tsc` in `npm run build` also checks web/src/lib/urlInput.test.ts, which imports ../../../testdata/url_normalize.json
# (the table shared with the extension and the Go server). Without this line the image build fails with TS2307.
COPY testdata /src/testdata
COPY web ./
RUN npm run gen:api && npm run build

# Static files only; the edge Nginx (infra/nginx) terminates TLS, rate-limits and proxies `/` here.
FROM nginx:1.27-alpine
COPY web/nginx-static.conf /etc/nginx/conf.d/default.conf
COPY --from=build /src/web/dist /usr/share/nginx/html
HEALTHCHECK --interval=10s --timeout=3s --retries=6 CMD wget -qO- http://127.0.0.1/index.html >/dev/null || exit 1
