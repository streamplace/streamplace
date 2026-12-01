FROM ubuntu:26.04

RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates ffmpeg && rm -rf /var/lib/apt/lists/*

COPY build-linux-amd64/streamplace /usr/local/bin/streamplace

ENV PATH="/usr/local/bin:$PATH"
ENV SP_DATA_DIR=/var/lib/streamplace

CMD ["streamplace"]
