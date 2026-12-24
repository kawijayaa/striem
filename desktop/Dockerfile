# Builds the desktop packages from the repository root into dist/:
#   docker build -f desktop/Dockerfile --build-arg VERSION=2.2.0 -o dist .
# Base images and downloads are pinned by digest.
FROM node:22-alpine3.24@sha256:1314fb30ec37592d5845e5a160d522c0e680972aa534549940b8d73bde88481a AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/index.html web/tsconfig.json web/vite.config.ts ./
COPY web/public ./public
COPY web/scripts ./scripts
COPY web/src ./src
RUN npm run build

FROM golang:1.27.5-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e AS source
WORKDIR /src
COPY go.mod go.sum ./
COPY desktop/go.mod desktop/go.sum ./desktop/
RUN cd desktop && go mod download
COPY internal ./internal
COPY web/embed.go ./web/
COPY --from=web /src/web/dist ./web/dist
COPY web/public/icon.svg ./web/public/
COPY LICENSE ./
COPY desktop ./desktop
WORKDIR /src/desktop
ARG VERSION=0.0.0
ENV VERSION=$VERSION

FROM web AS notices
COPY --from=source /usr/local/go /usr/local/go
COPY --from=source /go/pkg/mod /go/pkg/mod
COPY go.mod go.sum /src/
COPY internal /src/internal
COPY web/embed.go /src/web/
COPY web/licenses /src/web/licenses
COPY desktop /src/desktop
RUN PATH=/usr/local/go/bin:$PATH GOPATH=/go GOPROXY=off GOTOOLCHAIN=local /src/desktop/notices.sh > /THIRD-PARTY.txt

# Wails needs GTK 4.10. This is the oldest release in wide use with it, so
# what is built here runs on the newer ones too.
FROM ubuntu:24.04@sha256:541f4bc68ba6724c7bbf055e3f8e9fd1be134f690a5521a22e7904249ed82f09 AS linux
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates gcc libc6-dev pkg-config libgtk-4-dev libwebkitgtk-6.0-dev squashfs-tools desktop-file-utils
ADD --checksum=sha256:2fca8b443c92510f1483a883f60061ad09b46b978b2631c807cd873a47ec260d \
    https://github.com/AppImage/type2-runtime/releases/download/20251108/runtime-x86_64 /runtime
COPY --from=source /usr/local/go /usr/local/go
COPY --from=source /go/pkg/mod /root/go/pkg/mod
COPY --from=source /src /src
WORKDIR /src/desktop
ENV PATH=/usr/local/go/bin:$PATH
ARG VERSION=0.0.0
ENV VERSION=$VERSION
RUN CGO_ENABLED=1 go build -trimpath -tags production -ldflags="-s -w -X main.version=$VERSION" -o /app/usr/bin/striem-desktop .
COPY --from=notices /THIRD-PARTY.txt /app/usr/share/doc/striem/
RUN set -eu; id=io.github.kawijayaa.Striem; \
    cp ../LICENSE /app/usr/share/doc/striem/; \
    install -m755 linux/AppRun /app/AppRun; \
    install -Dm755 linux/install.sh /app/usr/share/striem/install.sh; \
    cp linux/$id.desktop linux/$id.xml /app/usr/share/striem/; \
    cp ../web/public/icon.svg /app/usr/share/striem/$id.svg; \
    install -Dm644 linux/$id.desktop /app/usr/share/applications/$id.desktop; \
    install -Dm644 linux/$id.xml /app/usr/share/mime/packages/$id.xml; \
    install -Dm644 ../web/public/icon.svg /app/usr/share/icons/hicolor/scalable/apps/$id.svg; \
    install -Dm644 icon.png /app/usr/share/icons/hicolor/256x256/apps/$id.png; \
    desktop-file-validate linux/$id.desktop; \
    { cat linux/$id.desktop; echo "X-AppImage-Version=$VERSION"; } > /app/$id.desktop; \
    cp icon.png /app/$id.png; ln -s $id.png /app/.DirIcon; \
    mkdir /out; mksquashfs /app /app.squashfs -root-owned -noappend -comp zstd -Xcompression-level 19 -mkfs-time 0 -all-time 0 -quiet -no-progress; \
    cat /runtime /app.squashfs > /out/Striem-$VERSION-x86_64.AppImage; \
    chmod 755 /out/Striem-$VERSION-x86_64.AppImage

FROM source AS windows
RUN apt-get update && apt-get install -y --no-install-recommends nsis icoutils
COPY --from=notices /THIRD-PARTY.txt windows/
# Version resources take four numbers.
RUN set -eu; numbers=$(echo "$VERSION" | grep -oE '^[0-9]+\.[0-9]+\.[0-9]+' || echo 0.0.0).0; \
    go run github.com/tc-hib/go-winres@v0.3.3 simply --arch amd64 --manifest gui --icon icon.png \
      --product-name Striem --file-description Striem --original-filename striem-desktop.exe \
      --product-version "$VERSION" --file-version "$numbers"; \
    CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -tags production \
      -ldflags="-s -w -H windowsgui -X main.version=$VERSION" -o windows/striem-desktop.exe .; \
    cp ../LICENSE windows/LICENSE.txt; \
    icotool -c -o windows/striem.ico icon.png; \
    mkdir /out; makensis -V2 -WX -DVERSION="$VERSION" -DNUMBERS="$numbers" -DOUT="/out/Striem-$VERSION-x64-setup.exe" windows/installer.nsi

FROM scratch
COPY --from=linux /out /
COPY --from=windows /out /
