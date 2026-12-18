FROM golang:1.22.12-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY internal/ ./internal/
COPY ci-adapter/ ./ci-adapter/
RUN CGO_ENABLED=0 go build -trimpath -o /ci-adapter ./ci-adapter

FROM alpine:3.22
RUN apk add --no-cache ca-certificates
COPY --from=build /ci-adapter /ci-adapter
USER 65532:65532
ENTRYPOINT ["/ci-adapter"]
