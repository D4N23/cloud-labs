# Setup local

Execute os comandos abaixo a partir da raiz do repositório.

## Validar dependências

```bash
go run ./bootstrap check
```

O bootstrap exige `docker`, `kind`, `kubectl` e `helm` no `PATH`, além do daemon Docker acessível. `git` e `dagger` só são necessários para o comando genérico `cloud-labs deploy`.

## Criar ou atualizar a plataforma

```bash
go run ./bootstrap up
```

O fluxo cria o registry e o cluster, configura os repositórios Helm, instala todos os componentes de `platform/`, faz build, push e deploy do `default-service` em `default-apps/containers/default-service` e publica o `default-frontend` em `default-apps/frontend` no SeaweedFS, expondo-o pelo Traefik.

O Traefik é instalado antes do SeaweedFS porque o manifesto de storage também
declara as UIs como um `IngressRoute`. Em um cluster novo, esse recurso só pode
ser aplicado depois que o chart do Traefik registrar seu CRD.

As rotas do `default-service` não vêm de um Ingress mantido manualmente. O
bootstrap valida `default-apps/containers/default-service/swagger.json`, gera os
Ingresses gerenciados pelo Kong e testa `GET /health` ao final. O Traefik encaminha
`api.localhost` e hosts com um único subdomínio, como `orders.api.localhost`, para
o gateway.

O acesso pelo host é permanente durante a vida do cluster e não depende de `kubectl port-forward`:

```text
http://api.localhost/health
http://default-frontend.localhost
http://grafana.localhost
http://prometheus.localhost
http://jaeger.localhost
http://traefik.localhost/dashboard/
http://localhost:8333
http://seaweedfs-files.localhost
http://seaweedfs-admin.localhost
```

Para executar a partir de outro diretório, informe explicitamente a raiz:

```bash
./cloud-labs up --root /caminho/para/cloud-labs
```

## Remover a plataforma

```bash
go run ./bootstrap down
```
