FROM golang:1.25-alpine AS builder

WORKDIR /src

COPY go.mod ./
COPY main.go metrics.go ./

RUN CGO_ENABLED=0 GOOS=linux go build \
	-trimpath \
	-ldflags="-s -w" \
	-o /out/pgbench-runner \
	.

FROM postgres:16-alpine

# The official image builds PostgreSQL from source and includes pgbench, so it
# does not depend on Alpine's PostgreSQL packages. Verify it during the image
# build so the runner cannot start without its benchmark executable.
RUN pgbench --version

COPY --from=builder --chown=postgres:postgres /out/pgbench-runner /usr/local/bin/pgbench-runner

# Numeric so runAsNonRoot can verify it. 70 is the image's postgres user.
USER 70:70

RUN test "$(id -un)" = postgres && test "$(id -u)" -eq 70 && test "$(id -g)" -eq 70

ENTRYPOINT ["/usr/local/bin/pgbench-runner"]
