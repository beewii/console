FROM golang:1.27.2-bookworm@sha256:5cf287a799e6b94384bad13d16b14904c531f51ba65792237e122ce42b392f61 AS gomod

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY scripts/vendor-templui-assets.sh ./scripts/vendor-templui-assets.sh
RUN ./scripts/vendor-templui-assets.sh

FROM node:26.12.0-bookworm-slim@sha256:298992629d69bbd5b2b03ad57094d8e4fcb3a8eeb7c4e25d29de656519568913 AS assets

WORKDIR /src
COPY package.json package-lock.json ./
COPY scripts ./scripts
RUN npm ci
COPY assets/css/globals.css ./assets/css/globals.css
COPY --from=gomod /src/assets/css/templui ./assets/css/templui
COPY internal ./internal
RUN npm run assets:vendor && npm run css:build

FROM golang:1.27.2-bookworm@sha256:5cf287a799e6b94384bad13d16b14904c531f51ba65792237e122ce42b392f61 AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=assets /src/assets/css/output.css ./assets/css/output.css
COPY --from=assets /src/assets/vendor/htmx.min.js ./assets/vendor/htmx.min.js
RUN make generate

ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILD_DATE=unknown
RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath \
    -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.date=${BUILD_DATE}" \
    -o /out/go-saas \
    ./cmd/go-saas

FROM gcr.io/distroless/static-debian13:nonroot@sha256:e2e927ec666bae08560abb3c55d0659eceabb657f56b6782ab500a9fc7f555e3

# shadcn-templ serves its component JS bundle from the embedded module files
# only with GO_ENV=production.
ENV GO_ENV=production
COPY --from=build /out/go-saas /go-saas
EXPOSE 8080 8443
USER nonroot:nonroot
ENTRYPOINT ["/go-saas"]
CMD ["serve"]
