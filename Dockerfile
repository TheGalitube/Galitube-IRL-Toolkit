FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
ARG TARGETARCH TARGETVARIANT VERSION=dev
RUN CGO_ENABLED=0 GOARCH=$TARGETARCH GOARM=${TARGETVARIANT#v} \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /out/galirl ./cmd/galirl
RUN mkdir -m 700 /data

FROM scratch
LABEL org.opencontainers.image.source=https://github.com/TheGalitube/Galitube-IRL-Toolkit
LABEL org.opencontainers.image.description="Self-hosted IRL streaming server, light enough for a Raspberry Pi"
LABEL org.opencontainers.image.licenses="GPL-3.0-only AND AGPL-3.0-only"
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build --chown=65532:65532 /data /data
COPY --from=build /out/galirl /usr/local/bin/galirl
COPY LICENSE LICENSES.md LICENSES/AGPL-3.0.txt /licenses/
ENV GALIRL_CONFIG=/data/galirl.toml
USER 65532:65532
VOLUME /data
EXPOSE 5000/udp 5001/udp 1935/tcp 8088/tcp
ENTRYPOINT ["galirl"]
CMD ["run", "-init"]
