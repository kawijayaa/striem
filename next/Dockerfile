# Build with the next/ directory as context: docker build -t striem next
# Base images are pinned by digest.
FROM node:22-alpine3.24@sha256:1314fb30ec37592d5845e5a160d522c0e680972aa534549940b8d73bde88481a AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/index.html web/tsconfig.json web/vite.config.ts ./
COPY web/public ./public
COPY web/scripts ./scripts
COPY web/src ./src
RUN npm run build && npm run budget

FROM golang:1.27.4-alpine3.24@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY web/embed.go ./web/
COPY --from=web /src/web/dist ./web/dist
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/striem ./cmd/striem \
 && mkdir -p /out/data /out/zoneinfo \
 && cp "$(go env GOROOT)/lib/time/zoneinfo.zip" /out/zoneinfo/

# The binary is static; time zones come from Go's own database.
FROM scratch
COPY --from=build /out/striem /striem
COPY --from=build /out/zoneinfo/zoneinfo.zip /zoneinfo.zip
COPY --from=build --chown=65532:65532 /out/data /data
USER 65532:65532
ENV ZONEINFO=/zoneinfo.zip STRIEM_DATA_DIR=/data
EXPOSE 8080
HEALTHCHECK --interval=10s --timeout=5s --start-period=120s --retries=6 CMD ["/striem", "healthcheck"]
VOLUME ["/data"]
ENTRYPOINT ["/striem"]
