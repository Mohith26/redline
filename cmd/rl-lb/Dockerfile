# Multi-stage Dockerfile for the Redline load balancer.
FROM golang:1.26-alpine AS build
WORKDIR /src
# Copy the module files and sources from the repo root; expect build context
# to be the repo root (not cmd/rl-lb). See docs/BUILD.md.
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /out/rl-lb ./cmd/rl-lb

FROM alpine:3.22
RUN apk add --no-cache ca-certificates
COPY --from=build /out/rl-lb /usr/local/bin/rl-lb
EXPOSE 8080 9090
ENTRYPOINT ["/usr/local/bin/rl-lb"]
