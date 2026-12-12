# check=error=true
FROM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go defaults.json ./
RUN CGO_ENABLED=0 GOTOOLCHAIN=local go build -mod=readonly -trimpath -o /out/hobot .

FROM debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e
LABEL org.opencontainers.image.source="https://github.com/haspadar/hobot"
LABEL org.opencontainers.image.description="HTTP fetching and scripted Chromium workflows"
# Debian stable supplies Chromium security updates when the image is rebuilt.
# hadolint ignore=DL3008
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates chromium fonts-liberation \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --create-home --uid 10001 hobot
USER 10001:10001
EXPOSE 3030
ENTRYPOINT ["/usr/bin/hobot"]
CMD ["serve", "--addr", "0.0.0.0:3030", "--allow-wildcard"]
COPY --from=build /out/hobot /usr/bin/hobot
