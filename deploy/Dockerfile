# docker build -f deploy/Dockerfile -t r6route-server .
# docker run -d --name r6route --network host --cap-add SYS_NICE --cap-add IPC_LOCK \
#   -e R6ROUTE_KEY=... r6route-server --realtime
# Host networking matters: Docker's userland proxy / NAT adds latency and jitter.
FROM rust:1-alpine AS build
RUN apk add --no-cache musl-dev
WORKDIR /src
COPY server/ .
RUN cargo build --release

FROM scratch
COPY --from=build /src/target/release/r6route-server /r6route-server
ENTRYPOINT ["/r6route-server"]
