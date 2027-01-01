# syntax=docker/dockerfile:1
ARG JAVA_VERSION=21
ARG MAVEN_VERSION=3.10
FROM maven:${MAVEN_VERSION}-eclipse-temurin-${JAVA_VERSION}-noble AS build
WORKDIR /src
COPY pom.xml ./
COPY src/ ./src/
RUN --mount=type=cache,target=/root/.m2/repository \
    mvn -B -ntp verify && \
    set -- target/*.jar && test "$#" -eq 1 && test -s "$1" && \
    cp "$1" application.jar && \
    java -Djarmode=tools -jar application.jar extract --layers --destination /layers && \
    test -s /layers/application/application.jar

FROM eclipse-temurin:${JAVA_VERSION}-jre-noble AS runtime
WORKDIR /app
COPY --from=build /layers/dependencies/ ./
COPY --from=build /layers/spring-boot-loader/ ./
COPY --from=build /layers/snapshot-dependencies/ ./
COPY --from=build /layers/application/ ./
ENV SERVER_PORT=8080
USER 10001:10001
EXPOSE 8080
ENTRYPOINT ["java", "-jar", "application.jar"]
