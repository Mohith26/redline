# Multi-stage build for the Redline echo target.
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY main.go ./
RUN go mod init echo >/dev/null 2>&1 && \
    CGO_ENABLED=0 go build -ldflags="-s -w" -o /out/echo ./main.go

FROM alpine:3.22
RUN apk add --no-cache ca-certificates
COPY --from=build /out/echo /usr/local/bin/echo
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/echo"]
