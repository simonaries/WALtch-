# WALtch runtime image.
# Includes mysqldump/mysql clients and the JRE for H2 backups.

FROM golang:1.23-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w \
    -X waltch/pkg/version.Version=$(git rev-parse --short HEAD 2>/dev/null || echo dev) \
    -X waltch/pkg/version.BuildCommit=$(git rev-parse --short HEAD 2>/dev/null || echo unknown) \
    -X waltch/pkg/version.BuildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
    -o /out/waltch .

FROM eclipse-temurin:21-jre-alpine AS runtime
RUN apk add --no-cache mysql-client ca-certificates tzdata && \
    addgroup -S waltch && adduser -S -G waltch waltch
COPY --from=builder /out/waltch /usr/local/bin/waltch
# Drop in a small H2 jar if you have one; otherwise mount it at runtime.
# COPY h2.jar /opt/h2/h2.jar
RUN mkdir -p /opt/h2 /var/lib/waltch && chown -R waltch:waltch /var/lib/waltch
USER waltch
WORKDIR /var/lib/waltch
EXPOSE 9090
ENTRYPOINT ["waltch"]
