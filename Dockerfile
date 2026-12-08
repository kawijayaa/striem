# Base images are pinned by digest; Dependabot proposes updates weekly.
FROM node:22-alpine3.24@sha256:1314fb30ec37592d5845e5a160d522c0e680972aa534549940b8d73bde88481a AS web
WORKDIR /src
COPY package.json package-lock.json ./
RUN npm ci
COPY tsconfig.json vite.config.js ./
COPY web/index.html web/kusto.html ./web/
COPY web/src ./web/src
COPY web/public ./web/public
RUN npm run build

FROM golang:1.27.4-alpine3.24@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build
WORKDIR /src
RUN apk add --no-cache gcc musl-dev
COPY go.mod go.sum ./
# Supply the independent compiler checkout with --build-context ksql=../ksql.
COPY --from=ksql / /ksql
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
RUN CGO_ENABLED=1 go build -tags sqlite_fts5 -trimpath -ldflags="-s -w" -o /out/striem ./cmd/striem

FROM alpine:3.25@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc
RUN addgroup -S striem && adduser -S -G striem striem
WORKDIR /app
COPY --from=build /out/striem /usr/local/bin/striem
RUN mkdir /data && chown striem:striem /data
USER striem
ENV STRIEM_DATA_DIR=/data
EXPOSE 8080
VOLUME ["/data"]
ENTRYPOINT ["striem"]
