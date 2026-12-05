# syntax=docker/dockerfile:1
FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/jobtrack ./cmd/jobtrack

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/jobtrack /jobtrack
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s CMD ["/jobtrack", "healthcheck"]
ENTRYPOINT ["/jobtrack"]
