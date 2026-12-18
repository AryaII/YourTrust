# Build context: repository root (the image carries db/migrations for `api migrate up`).
#   docker build -f server/Dockerfile .
FROM golang:1.23 AS build
WORKDIR /src/server
COPY server/go.mod server/go.sum ./
RUN go mod download
COPY server/ ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/api ./cmd/api \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/worker ./cmd/worker

FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /out/api /out/worker /app/
COPY db/migrations /app/db/migrations
ENV YT_MIGRATIONS_DIR=/app/db/migrations
USER nonroot:nonroot
EXPOSE 8080
CMD ["/app/api", "serve"]
