# Two binaries, one image: the appview and the indexer share everything but their
# arguments, and neither needs a shell or a package manager at runtime.
# cc-debian12 rather than static: the Rust node binary is dynamically linked, and a
# static image has no loader to run it. The Go binaries do not care.
FROM gcr.io/distroless/cc-debian12:nonroot
COPY appview /appview
COPY indexer /appview-indexer
COPY actors /appview-actors
ENTRYPOINT ["/appview"]
