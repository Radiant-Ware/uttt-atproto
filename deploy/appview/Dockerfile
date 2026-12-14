# Two binaries, one image: the appview and the indexer share everything but their
# arguments, and neither needs a shell or a package manager at runtime.
# ubuntu:24.04 rather than distroless: the Rust node binary is dynamically linked against
# glibc 2.38+, and this base has 2.39. The Go binaries are static and do not care.
FROM ubuntu:24.04
# ubuntu:24.04 ships no trust store. Without this the indexer's websocket dial fails with
# "certificate signed by unknown authority" and retries forever — silently, because the
# appview beside it needs no outbound TLS and kept answering.
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates \
 && rm -rf /var/lib/apt/lists/*
COPY appview /appview
COPY indexer /appview-indexer
COPY actors /appview-actors
ENTRYPOINT ["/appview"]
