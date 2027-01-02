# syntax=docker/dockerfile:1
ARG RUBY_VERSION=3.4
FROM ruby:${RUBY_VERSION}-slim-bookworm AS base
WORKDIR /app
ENV BUNDLE_PATH=/bundle BUNDLE_FROZEN=true BUNDLE_WITHOUT=development:test RACK_ENV=production

FROM base AS build
RUN apt-get update && apt-get install -y --no-install-recommends build-essential && rm -rf /var/lib/apt/lists/*
COPY Gemfile Gemfile.lock ./
RUN bundle install && bundle check && bundle info puma

FROM base AS runtime
COPY --from=build /bundle/ /bundle/
COPY . .
RUN test -s config.ru
ENV HOME=/tmp PORT=8080
USER 10001:10001
EXPOSE 8080
CMD ["bundle", "exec", "puma", "-b", "tcp://0.0.0.0:8080", "config.ru"]
