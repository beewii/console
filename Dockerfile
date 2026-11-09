FROM golang:1.27.3-bookworm@sha256:972b4110ba0f47539a975c31e52c64765e1ff19f2d74469ae4a595c6676e80a5 AS gomod

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY scripts/vendor-templui-assets.sh ./scripts/vendor-templui-assets.sh
RUN ./scripts/vendor-templui-assets.sh

FROM node:26.13.0-bookworm-slim@sha256:add5c17c14752c54d2f3d519ec46a3815684d41c33f198bcb09fb998f7dcbf68 AS assets

WORKDIR /src
COPY package.json package-lock.json ./
COPY scripts ./scripts
RUN npm ci
COPY assets/css/globals.css assets/css/beewii.css ./assets/css/
COPY --from=gomod /src/assets/css/templui ./assets/css/templui
COPY internal ./internal
RUN npm run assets:vendor && npm run css:build

FROM golang:1.27.3-bookworm@sha256:972b4110ba0f47539a975c31e52c64765e1ff19f2d74469ae4a595c6676e80a5 AS build

WORKDIR /src
# Only the dependency files key these layers, so a source change keeps them.
COPY go.mod go.sum Makefile ./
RUN go mod download
RUN make tools/templ/bin/templ
# Same flags as the final build, which reuses this compilation.
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath std
# Only what the binary embeds and compiles, so a documentation change rebuilds nothing.
COPY assets ./assets
COPY cmd ./cmd
COPY internal ./internal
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

FROM gcr.io/distroless/static-debian13:nonroot@sha256:25ac8f0c3b2334a9eb05452266bd4697864a8c8ef0ef71e5e6480d7f92868329

COPY --from=build /out/console /console
EXPOSE 8080 8443
USER nonroot:nonroot
ENTRYPOINT ["/console"]
CMD ["serve"]
