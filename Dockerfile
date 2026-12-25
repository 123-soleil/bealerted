# Image of bealerted:
#
#   docker build -t bealerted --build-arg VERSION="$(git describe --tags --always)" .
#
# The build stage runs on the platform of the machine and compiles for the others, so no
# emulation is needed.
FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.27.5-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .

ARG VERSION=dev
ARG TARGETOS
ARG TARGETARCH
ARG TARGETVARIANT
RUN export GOOS=$TARGETOS GOARCH=$TARGETARCH GOARM=${TARGETVARIANT#v} && \
    make build licenses VERSION="$VERSION" && mkdir /state

# No shell and no package manager. It has the certificate authorities.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

ARG VERSION=dev
LABEL org.opencontainers.image.title="bealerted" \
      org.opencontainers.image.description="Open source alerting for Prometheus, VictoriaMetrics and VictoriaLogs" \
      org.opencontainers.image.url="https://bealerted.github.io" \
      org.opencontainers.image.source="https://github.com/bealerted/bealerted" \
      org.opencontainers.image.licenses="AGPL-3.0-or-later" \
      org.opencontainers.image.version="$VERSION"

# ba-tool checks the files before a start, and manages the bealerted that runs.
COPY --from=build /src/bin/bealerted /src/bin/ba-tool /usr/bin/
COPY --from=build /src/LICENSE /src/bin/THIRD_PARTY_LICENSES /src/bin/THIRD_PARTY_LICENSES.ba-utils /usr/share/doc/bealerted/
# The state is in "data" by default. A new volume takes this owner.
COPY --from=build --chown=65532:65532 /state /var/lib/bealerted

USER 65532:65532
WORKDIR /var/lib/bealerted
EXPOSE 8880
ENTRYPOINT ["/usr/bin/bealerted"]
