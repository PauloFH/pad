# Multi-arquitetura (amd64 e arm64): o Go compila para o alvo na máquina do build,
# sem emular a outra arquitetura. O estágio final não roda nada, então também não precisa.
FROM --platform=$BUILDPLATFORM golang:1.26 AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /pad . && mkdir /data

FROM scratch
COPY --from=build /pad /pad
# o volume nomeado herda esse dono, então o processo sem root consegue gravar
COPY --from=build --chown=65534:65534 /data /data
ENV PAD_DATA=/data PAD_ADDR=:8080
USER 65534:65534
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["/pad"]
