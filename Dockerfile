# Multi-arquitetura (amd64 e arm64): o Go compila para o alvo na máquina do build,
# sem emular a outra arquitetura. O estágio final não roda nada, então também não precisa.
FROM --platform=$BUILDPLATFORM golang:1.26 AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /pad .

FROM scratch
COPY --from=build /pad /pad
# nada em disco: tudo fica no PostgreSQL de DATABASE_URL
ENV PAD_ADDR=:8080
USER 65534:65534
EXPOSE 8080
ENTRYPOINT ["/pad"]
