FROM golang:1.27-alpine AS build
ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=$GOPROXY CGO_ENABLED=0
WORKDIR /src
COPY . .
# Если рядом лежит vendor/ (сборка там, где proxy.golang.org недоступен), модули берутся из него.
RUN if [ -d vendor ]; then export GOFLAGS=-mod=vendor; else go mod download; fi \
 && go build -trimpath -ldflags="-s -w" -o /out/bin/api ./cmd/api \
 && go build -trimpath -ldflags="-s -w" -o /out/bin/lanwashctl ./cmd/lanwashctl \
 && mkdir -p /out/data/media

FROM gcr.io/distroless/static-debian12:nonroot
LABEL org.opencontainers.image.title=lanwash-backend
COPY --from=build /out/bin/ /usr/local/bin/
# Каталог для фото принадлежит nonroot: Docker перенесёт владельца в новый том.
COPY --from=build --chown=65532:65532 /out/data /data
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/api"]
