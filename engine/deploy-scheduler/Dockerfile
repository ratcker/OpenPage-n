FROM golang:1.22.12-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY internal/ ./internal/
COPY manifest-generator/ ./manifest-generator/
COPY gitops-writer/ ./gitops-writer/
COPY deploy-scheduler/ ./deploy-scheduler/
RUN CGO_ENABLED=0 go build -trimpath -o /deploy-scheduler ./deploy-scheduler

FROM alpine:3.22
RUN apk add --no-cache ca-certificates git openssh-client \
    && adduser -D -u 65532 -h /home/scheduler scheduler \
    && mkdir -p /var/lib/openpage/state /var/lib/openpage/worktree /home/scheduler/.ssh \
    && chmod 0700 /var/lib/openpage/state /var/lib/openpage/worktree /home/scheduler/.ssh \
    && chown -R 65532:65532 /var/lib/openpage /home/scheduler/.ssh
RUN case "$(apk --print-arch)" in \
      x86_64) arch=amd64; sha=86584a54def73570558f66f5111cc53dfed56689637ae32c1201205d494f54fb ;; \
      aarch64) arch=arm64; sha=31c5794dd55c66a51e6b7d2e2ac7a114ae8b1de41ff1d9ba51748ac973b06a08 ;; \
      *) exit 1 ;; \
    esac \
    && wget -q "https://get.helm.sh/helm-v4.3.0-linux-${arch}.tar.gz" -O /tmp/helm.tar.gz \
    && echo "${sha}  /tmp/helm.tar.gz" | sha256sum -c - \
    && tar -xzf /tmp/helm.tar.gz -C /usr/local/bin --strip-components=1 "linux-${arch}/helm" \
    && rm /tmp/helm.tar.gz
COPY --from=build /deploy-scheduler /deploy-scheduler
COPY charts/openpage-app/ /charts/openpage-app/
ENV SCHEDULER_CHART_DIR=/charts/openpage-app \
    SCHEDULER_STATE_DIR=/var/lib/openpage/state \
    GITOPS_REPO_DIR=/var/lib/openpage/gitops
USER 65532:65532
ENTRYPOINT ["/deploy-scheduler"]
