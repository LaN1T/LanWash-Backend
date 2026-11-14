#!/usr/bin/env bash
# Проверка конфигов nginx в контейнере той же версии, что на сервере (1.24), с временным сертификатом:
# синтаксис (nginx -t), затем заголовки и кэширование на тестовых файлах.
# Запуск на машине с Docker, например: devbox run "deploy/nginx/check.sh"
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/sites" "$tmp/le"
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=lanwash.test \
  -keyout "$tmp/le/key.pem" -out "$tmp/le/cert.pem" 2>/dev/null
: > "$tmp/le/options-ssl-nginx.conf"
for f in "$here"/*.conf; do
  sed -e 's|/etc/letsencrypt/live/[^/]*/fullchain.pem|/etc/letsencrypt/cert.pem|' \
      -e 's|/etc/letsencrypt/live/[^/]*/privkey.pem|/etc/letsencrypt/key.pem|' \
      -e '/ssl_dhparam/d' "$f" > "$tmp/sites/$(basename "$f")"
done
for site in lanwash-app; do
  mkdir -p "$tmp/www/$site/current/assets" "$tmp/www/$site/current/fonts"
  echo "<!doctype html><title>$site</title>" > "$tmp/www/$site/current/index.html"
  for i in $(seq 1 100); do echo "console.log('lanwash $i')"; done > "$tmp/www/$site/current/assets/app-1a2b3c.js"
  echo "font" > "$tmp/www/$site/current/fonts/f.ttf"
done
echo "self.addEventListener('install', () => {})" > "$tmp/www/lanwash-app/current/sw.js"
chmod -R a+rX "$tmp"

name=lanwash-nginx-check-$$
mounts=(-v "$here/snippets:/etc/nginx/snippets:ro" -v "$tmp/sites:/etc/nginx/conf.d:ro"
  -v "$tmp/le:/etc/letsencrypt:ro" -v "$tmp/www:/var/www:ro")
docker run --rm "${mounts[@]}" nginx:1.24-alpine nginx -t 2>&1 | grep -E 'syntax|test|emerg'
docker run -d --name "$name" "${mounts[@]}" nginx:1.24-alpine >/dev/null
trap 'docker rm -f "$name" >/dev/null 2>&1; rm -rf "$tmp"' EXIT
sleep 1

# curl из отдельного контейнера в сетевом пространстве nginx: в образе nginx нет curl.
curl() { docker run --rm --network "container:$name" curlimages/curl:8.10.1 "$@"; }

fail=0
# expect <хост> <путь> <ожидаемый код> <строка, которая должна быть в заголовках>...
expect() {
  local host=$1 path=$2 code=$3
  shift 3
  local headers
  headers=$(curl -sk -o /dev/null -D - -H "Host: $host" -H "Accept-Encoding: gzip" "https://127.0.0.1:8081$path")
  for want in "HTTP/1.1 $code" "$@"; do
    if ! grep -qiF -- "$want" <<<"$headers"; then
      echo "FAIL $host$path: нет «$want»"
      fail=1
    fi
  done
}
security=("Strict-Transport-Security: max-age=31536000" "X-Content-Type-Options: nosniff" "frame-ancestors 'self'" "Server: nginx" )
expect app.lanwash.ru / 200 "no-store" "${security[@]}"
expect app.lanwash.ru /visits/123 200 "no-store" "${security[@]}"
expect app.lanwash.ru /sw.js 200 "no-store" "${security[@]}"
expect app.lanwash.ru /assets/app-1a2b3c.js 200 "immutable" "Content-Encoding" "${security[@]}"
expect app.lanwash.ru /assets/old-chunk.js 404 "${security[@]}"
if curl -sk -o /dev/null -D - -H "Host: app.lanwash.ru" https://127.0.0.1:8081/ | grep -qi 'Server: nginx/'; then
  echo "FAIL: версия nginx в заголовке Server"
  fail=1
fi
[ "$fail" = 0 ] && echo "nginx: заголовки и кэширование в порядке"
exit "$fail"
