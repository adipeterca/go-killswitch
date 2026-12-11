FROM golang:1.26 AS builder

WORKDIR /app

COPY go.mod ./
RUN go mod download

COPY *.go ./

RUN CGO_ENABLED=0 GOOS=linux go build -o go-killswitch .

# Use 10000 as it's highly unlikely that it already exists on the host server
# One can check with 'getent passwd 10000' just to be sure
RUN mkdir -p /out/log && chown 10000:10000 /out/log


FROM scratch

WORKDIR /

ENV GO_KILLSWITCH_LISTEN_ADDR=":8080"
ENV GO_KILLSWITCH_LOG_FILE="/var/log/killswitch/api.log"
ENV GO_KILLSWITCH_TRIGGER_FILE="/run/killswitch/shutdown_server_initiated"

COPY --from=builder /app/go-killswitch /go-killswitch
COPY --from=builder --chown=10000:10000 /out/log /var/log/killswitch

USER 10000:10000

EXPOSE 8080

ENTRYPOINT ["/go-killswitch"]