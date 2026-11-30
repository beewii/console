FROM golang:1.27.4-bookworm@sha256:ce59b41415e2524ae99926fe1f37ce48ba8c194dcbd2a56a65436cdcefa2bd34 AS gomod

WORKDIR /src
COPY go.mod go.sum ./
# The replace target of the plugin SDK must exist before go mod download.
COPY pkg/pluginsdk/go.mod pkg/pluginsdk/go.sum ./pkg/pluginsdk/
RUN go mod download
COPY scripts/vendor-templui-assets.sh ./scripts/vendor-templui-assets.sh
RUN ./scripts/vendor-templui-assets.sh

FROM node:26.13.1-bookworm-slim@sha256:0042e17d232a87a2cd485be1da7900fca4d10a4ad11b29e9285da1d2e54798c9 AS assets

WORKDIR /src
COPY package.json package-lock.json ./
COPY scripts ./scripts
RUN npm ci
COPY assets/css/globals.css assets/css/beewii.css ./assets/css/
COPY --from=gomod /src/assets/css/templui ./assets/css/templui
COPY internal ./internal
COPY plugins ./plugins
RUN npm run assets:vendor && npm run css:build

FROM golang:1.27.4-bookworm@sha256:ce59b41415e2524ae99926fe1f37ce48ba8c194dcbd2a56a65436cdcefa2bd34 AS build

WORKDIR /src
# Only the dependency files key these layers, so a source change keeps them.
COPY go.mod go.sum Makefile ./
COPY pkg/pluginsdk/go.mod pkg/pluginsdk/go.sum ./pkg/pluginsdk/
RUN go mod download
RUN make tools/templ/bin/templ
# Same flags as the final build, which reuses this compilation.
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath std
# Only what the binary embeds and compiles, so a documentation change rebuilds nothing.
COPY assets ./assets
COPY cmd ./cmd
COPY internal ./internal
COPY pkg ./pkg
COPY --from=assets /src/assets/css/output.css ./assets/css/output.css
COPY --from=assets /src/assets/vendor/htmx.min.js ./assets/vendor/htmx.min.js
COPY --from=gomod /src/assets/js ./assets/js
RUN make generate

ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILD_DATE=unknown
RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath \
    -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.date=${BUILD_DATE}" \
    -o /out/console \
    ./cmd/console
# After the server, so a plugin change keeps the layers above. Same flags as
# make plugin-%.
COPY plugins ./plugins
# Plugin templates are generated here, after the server layers.
RUN make generate
RUN set -e; mkdir -p /out/plugins; \
    for main in plugins/*/main.go; do \
        [ -e "$main" ] || continue; \
        name="${main#plugins/}"; name="${name%/main.go}"; \
        CGO_ENABLED=0 GOOS=linux go build -trimpath -o "/out/plugins/$name" "./plugins/$name"; \
    done

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

COPY --from=build /out/console /console
# Conveyed object code carries its license and the plugin permission.
COPY LICENSE.md LICENSE-EXCEPTION /usr/share/doc/console/
# The plugins carry the Apache-2.0 SDK, at the path LICENSE.md names.
COPY pkg/pluginsdk/LICENSE /usr/share/doc/console/pkg/pluginsdk/LICENSE
# Root-owned and read-only: the nonroot user runs the plugins but cannot
# change them, which the plugin scan also requires.
COPY --from=build --chown=0:0 --chmod=0555 /out/plugins/ /plugins/
ENV CONSOLE_PLUGINS_DIR=/plugins
EXPOSE 8080 8443
USER nonroot:nonroot
ENTRYPOINT ["/console"]
CMD ["serve"]
