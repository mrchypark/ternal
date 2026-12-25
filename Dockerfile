FROM --platform=$BUILDPLATFORM mirror.gcr.io/library/golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS build-base

WORKDIR /src
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl \
    && rm -rf /var/lib/apt/lists/*

COPY go.mod go.sum ./
RUN go mod download
COPY . .

FROM build-base AS build-headless
ARG TARGETARCH
ARG OSS_TAGS=""
RUN rm -rf frontend internal/web
RUN tags="headless${OSS_TAGS:+,$OSS_TAGS}" \
    && CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} go build -tags "$tags" -trimpath -ldflags='-s -w -buildid=' -o /out/ternal-api ./cmd/ternal-api \
    && CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} go build -tags "$tags" -trimpath -ldflags='-s -w -buildid=' -o /out/ternal-anchor ./cmd/ternal-anchor \
    && install -d -o 65532 -g 65532 -m 0700 /out/data/ternal

FROM scratch AS headless
COPY --from=build-headless /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build-headless --chown=65532:65532 /out/data /data
COPY --from=build-headless --chown=65532:65532 /out/ternal-api /usr/local/bin/ternal-api
COPY --from=build-headless --chown=65532:65532 /out/ternal-anchor /usr/local/bin/ternal-anchor

ENV TERNAL_BIND=0.0.0.0:3000 \
    TERNAL_DATA_DIR=/data/ternal \
    TERNAL_UI_ENABLED=false
EXPOSE 3000
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/ternal-api"]

FROM build-base AS build
ARG TARGETARCH
ARG OSS_TAGS=""
RUN ./frontend/build.sh
RUN if [ -n "$OSS_TAGS" ]; then \
      CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} go build -tags "$OSS_TAGS" -trimpath -ldflags='-s -w -buildid=' -o /out/ternal-api ./cmd/ternal-api \
      && CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} go build -tags "$OSS_TAGS" -trimpath -ldflags='-s -w -buildid=' -o /out/ternal-anchor ./cmd/ternal-anchor; \
    else \
      CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} go build -trimpath -ldflags='-s -w -buildid=' -o /out/ternal-api ./cmd/ternal-api \
      && CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} go build -trimpath -ldflags='-s -w -buildid=' -o /out/ternal-anchor ./cmd/ternal-anchor; \
    fi \
    && install -d -o 65532 -g 65532 -m 0700 /out/data/ternal

FROM scratch AS runtime
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build --chown=65532:65532 /out/data /data
COPY --from=build --chown=65532:65532 /out/ternal-api /usr/local/bin/ternal-api
COPY --from=build --chown=65532:65532 /out/ternal-anchor /usr/local/bin/ternal-anchor

ENV TERNAL_BIND=0.0.0.0:3000 \
    TERNAL_DATA_DIR=/data/ternal
EXPOSE 3000
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/ternal-api"]
