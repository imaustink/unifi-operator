# In-memory UniFi Network API for end-to-end tests. hack/e2e.sh cross-compiles
# the binary on the host and builds this from a context holding only that binary,
# so the image build needs no Go toolchain and almost no builder disk.
FROM gcr.io/distroless/static:nonroot
COPY fake-unifi /fake-unifi
USER 65532:65532
ENTRYPOINT ["/fake-unifi"]
