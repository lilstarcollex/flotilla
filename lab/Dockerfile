FROM scratch
ADD alpine.tar.gz /
ADD go.tar.gz /usr/local
COPY apk /apk/
RUN apk add --no-network /apk/*.apk
ENV PATH=/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin GOTOOLCHAIN=local GOPROXY=off GOTELEMETRY=off GOCACHE=/cache CGO_ENABLED=0
WORKDIR /src
CMD ["sh"]
