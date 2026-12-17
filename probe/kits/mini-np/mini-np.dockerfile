# syntax=docker/dockerfile:1
FROM ubuntu:24.04
RUN apt-get update && apt-get install -y --no-install-recommends bash ca-certificates curl sudo && rm -rf /var/lib/apt/lists/* && useradd -m -u 1000 -s /bin/bash agent
