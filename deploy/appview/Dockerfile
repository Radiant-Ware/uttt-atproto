# Two binaries, one image: the appview and the indexer share everything but their
# arguments, and neither needs a shell or a package manager at runtime.
FROM gcr.io/distroless/static-debian12:nonroot
COPY appview /appview
COPY indexer /appview-indexer
ENTRYPOINT ["/appview"]
