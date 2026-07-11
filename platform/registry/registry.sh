#!/bin/bash

REGISTRY_NAME="cloudlabs-registry"
REGISTRY_PORT="5001"

echo "Criando registry local..."

docker run -d --restart=always  -p "${REGISTRY_PORT}:5000"  --name "${REGISTRY_NAME}" registry:2

echo "Registry criado:"
echo "localhost:${REGISTRY_PORT}"