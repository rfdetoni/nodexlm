FROM golang:1.27.4-bookworm@sha256:ce59b41415e2524ae99926fe1f37ce48ba8c194dcbd2a56a65436cdcefa2bd34 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/nodexlm ./cmd/nodexlm

FROM debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates libstdc++6 libgomp1 \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 10001 nodexlm && useradd --uid 10001 --gid 10001 --no-create-home nodexlm \
    && mkdir /data && chown nodexlm:nodexlm /data && chmod 700 /data
COPY --from=build /out/nodexlm /usr/local/bin/nodexlm
USER 10001:10001
ENV NODEXLM_HOME=/data
VOLUME /data
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 CMD ["nodexlm", "healthcheck"]
ENTRYPOINT ["nodexlm"]
CMD ["host"]
