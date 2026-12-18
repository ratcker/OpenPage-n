ARG K3S_IMAGE
FROM ${K3S_IMAGE}
ADD --checksum=sha256:b8a1cb9414a92d72552becff805b004ea9d456188877c218ce9e64e1eef97f31 \
    https://github.com/bitnami-labs/sealed-secrets/releases/download/v0.35.0/controller.yaml /init/controller.yaml
COPY bootstrap.sh rbac.yaml /init/
ENTRYPOINT ["/bin/sh", "/init/bootstrap.sh"]
