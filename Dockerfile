# switchboard has no dependencies outside Go's standard library.
FROM golang:1.24 AS build
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /switchboard ./cmd/switchboard
# The usage folder, owned by distroless's nonroot user: a new volume mounted
# there takes this ownership, so switchboard can write its log.
RUN mkdir -p /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /switchboard /switchboard
COPY --from=build --chown=65532:65532 /out/data /data
# Inside a container, 127.0.0.1 cannot be reached through the published port.
# These take precedence over the file's listen, usage_dir and scores_file; the
# config path lets `check` and `usage` run without -config.
ENV SWITCHBOARD_CONFIG=/etc/switchboard/switchboard.json \
    SWITCHBOARD_LISTEN=0.0.0.0:4350 \
    SWITCHBOARD_USAGE_DIR=/data \
    SWITCHBOARD_SCORES_FILE=/evals/scores.json
EXPOSE 4350
ENTRYPOINT ["/switchboard"]
CMD ["serve"]
