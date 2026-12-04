FROM golang:1.27 AS build
ARG CMD
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/service ./cmd/${CMD}

FROM alpine:3
RUN apk add --no-cache ca-certificates && adduser -D -H -u 10001 app
COPY --from=build /out/service /usr/local/bin/service
USER app
ENTRYPOINT ["service"]
