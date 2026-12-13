# syntax=docker/dockerfile:1
FROM node:22-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM golang:1.26-alpine AS go
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/upstreamr ./cmd/upstreamr

FROM alpine:3.22
# git does the patch-id, range-diff and merge-tree work on bare mirrors
RUN apk add --no-cache git ca-certificates tzdata && adduser -D -u 10001 upstreamr \
 && mkdir /data && chown upstreamr /data
USER upstreamr
WORKDIR /home/upstreamr
COPY --from=go /out/upstreamr /usr/local/bin/upstreamr
ENV UPSTREAMR_DATA_DIR=/data
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["upstreamr"]
CMD ["serve"]
