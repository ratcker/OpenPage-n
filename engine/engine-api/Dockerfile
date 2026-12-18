FROM golang:1.22.12-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY internal/ ./internal/
COPY engine-api/ ./engine-api/
RUN CGO_ENABLED=0 go build -trimpath -o /engine-api ./engine-api
RUN CGO_ENABLED=0 GOBIN=/out go install -tags postgres github.com/golang-migrate/migrate/v4/cmd/migrate@v4.17.1

FROM scratch
COPY --from=build /engine-api /engine-api
COPY --from=build /out/migrate /migrate
COPY migrations/ /migrations/
USER 65532:65532
EXPOSE 4444
ENTRYPOINT ["/engine-api"]
