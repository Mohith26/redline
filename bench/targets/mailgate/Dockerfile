# syntax=docker/dockerfile:1
FROM golang:1.22-alpine AS build
ARG SVC=gateway
WORKDIR /src
COPY src/${SVC}/ ./
RUN CGO_ENABLED=0 go build -o /out/app ./...

FROM alpine:3.22
LABEL redline.managed=true
COPY --from=build /out/app /app
EXPOSE 8080
ENTRYPOINT ["/app"]
