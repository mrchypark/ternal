FROM mirror.gcr.io/library/golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS build

WORKDIR /src
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl \
    && rm -rf /var/lib/apt/lists/*

COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN ./frontend/build.sh
RUN CGO_ENABLED=0 GOOS=linux go build -tags s3,gcs,azure -trimpath -ldflags='-s -w -buildid=' -o /out/ternal-api ./cmd/ternal-api \
    && CGO_ENABLED=0 GOOS=linux go build -tags s3,gcs,azure -trimpath -ldflags='-s -w -buildid=' -o /out/ternal-anchor ./cmd/ternal-anchor \
    && install -d -o 65532 -g 65532 -m 0700 /out/data/ternal

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build --chown=65532:65532 /out/data /data
COPY --from=build --chown=65532:65532 /out/ternal-api /usr/local/bin/ternal-api
COPY --from=build --chown=65532:65532 /out/ternal-anchor /usr/local/bin/ternal-anchor

ENV TERNAL_BIND=0.0.0.0:3000 \
    TERNAL_DATA_DIR=/data/ternal
EXPOSE 3000
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/ternal-api"]
