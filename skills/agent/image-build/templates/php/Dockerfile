# syntax=docker/dockerfile:1
ARG PHP_VERSION=8.4
FROM dunglas/frankenphp:1-php${PHP_VERSION}-bookworm AS base
WORKDIR /app
RUN cp "$PHP_INI_DIR/php.ini-production" "$PHP_INI_DIR/php.ini"

FROM base AS build
WORKDIR /build
COPY --from=composer/composer:2-bin /composer /usr/local/bin/composer
RUN apt-get update && apt-get install -y --no-install-recommends unzip && rm -rf /var/lib/apt/lists/*
COPY . .
RUN test -s composer.lock && test -s public/index.php && \
    composer validate --no-check-publish --no-plugins && \
    composer install --no-dev --no-interaction --no-progress --prefer-dist --no-plugins --no-scripts --optimize-autoloader && \
    composer check-platform-reqs --no-dev --no-plugins

FROM base AS runtime
RUN setcap -r /usr/local/bin/frankenphp && chown -R 10001:10001 /config/caddy /data/caddy
COPY --from=build /build/ /app/
ENV SERVER_NAME=:8080
USER 10001:10001
EXPOSE 8080
CMD ["frankenphp", "run", "--config", "/etc/frankenphp/Caddyfile", "--adapter", "caddyfile"]
