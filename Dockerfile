FROM alpine:latest
ARG TARGETARCH
# The binary names musl's loader (make docker_bins) and loads codecs at
# runtime: libvpx (VP8 to browsers) and libjpeg-turbo. No H264 codec ships
# in the image; one the host provides (a GPU's, through VAAPI or NVIDIA's
# driver mounted in) is used.
RUN apk --no-cache add ca-certificates libvpx libturbojpeg
WORKDIR /app
COPY bin/hydris-${TARGETARCH:-amd64} hydris
EXPOSE 50051
ENTRYPOINT ["./hydris"]
