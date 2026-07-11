# Setup local

Execute os comandos abaixo a partir da raiz do repositório.

## Validar dependências

```bash
go run ./bootstrap check
```

O bootstrap exige `docker`, `kind`, `kubectl` e `helm` no `PATH`, além do daemon Docker acessível.

## Criar ou atualizar a plataforma

```bash
go run ./bootstrap up
```

O fluxo cria o registry e o cluster, configura os repositórios Helm, instala todos os componentes de `platform/` e faz build, push e deploy do `default-service`.

O acesso pelo host é permanente durante a vida do cluster e não depende de `kubectl port-forward`:

```text
http://api.localhost/health
http://grafana.localhost
http://prometheus.localhost
http://jaeger.localhost
http://traefik.localhost/dashboard/
```

Para executar a partir de outro diretório, informe explicitamente a raiz:

```bash
./cloud-labs up --root /caminho/para/cloud-labs
```

## Remover a plataforma

```bash
go run ./bootstrap down
```
