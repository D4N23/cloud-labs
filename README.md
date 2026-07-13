# Cloud Labs

Plataforma Kubernetes local e reutilizável, baseada em Kind, para validar o fluxo:

```text
Client -> Traefik -> Kong -> Istio Ambient/Waypoint -> Service -> Pod
```

O bootstrap instala o cluster, gateway, mesh, storage e stack de observabilidade usando os manifests e values mantidos em `platform/`. Os diretórios em `default-apps/` são apenas aplicações de exemplo para testar o contrato.

## Pré-requisitos

- Docker com o daemon em execução
- Kind
- kubectl
- Helm
- Git e Dagger CLI para executar `cloud-labs deploy` em projetos externos
- Go 1.26 ou superior para executar a partir do código-fonte

Valide o ambiente sem alterar o cluster:

```bash
go run ./bootstrap check
```

## Subir a plataforma

```bash
go run ./bootstrap up
```

O comando é idempotente: execuções posteriores atualizam os releases Helm, reaplicam os manifests, publicam uma nova imagem `localhost:5001/default-service:v1` e republicam o frontend padrão no SeaweedFS.

Também é possível compilar um binário:

```bash
go build -o cloud-labs ./bootstrap
./cloud-labs up
```

Ao concluir, os serviços ficam disponíveis diretamente no host, sem `port-forward`:

- API: `http://api.localhost/health`
- Frontend: `http://default-frontend.localhost`
- Grafana: `http://grafana.localhost`
- Prometheus: `http://prometheus.localhost`
- Jaeger: `http://jaeger.localhost`
- Traefik: `http://traefik.localhost/dashboard/`
- SeaweedFS S3: `http://localhost:8333`
- SeaweedFS File UI: `http://seaweedfs-files.localhost`
- SeaweedFS Admin UI: `http://seaweedfs-admin.localhost`

Os endereços `*.localhost` são resolvidos pelo próprio sistema para `127.0.0.1`. O Kind publica as portas somente na interface local da máquina.
Os buckets usados por projetos `static` recebem apenas permissão de leitura anônima, necessária para o Traefik servir seus arquivos; no laboratório local isso continua limitado à máquina anfitriã.

Para consultar a senha inicial do Grafana:

```bash
kubectl get secret -n monitoring monitoring-grafana \
  -o jsonpath='{.data.admin-password}' | base64 -d
```

## Deploy local com Dagger

O MVP de CI/CD executa aplicações containerizadas e estáticas a partir da branch configurada, sem trocar a branch ou alterar o working tree do desenvolvedor:

```bash
go run ./bootstrap deploy default-service
go run ./bootstrap deploy default-frontend
```

Ou, usando o binário compilado:

```bash
./cloud-labs deploy default-service
```

O fluxo:

1. resolve a branch configurada para um SHA;
2. cria um Git worktree temporário em modo detached;
3. valida o `swagger.json` e o contrato obrigatório `GET /health` para APIs;
4. executa o Dockerfile com Dagger;
5. publica a imagem no registry local ou envia o artefato para um object store S3-compatible;
6. atualiza o Deployment e aguarda o rollout quando o projeto é do tipo `container`;
7. cria ou atualiza no Kong as rotas públicas declaradas no OpenAPI;
8. valida `GET /health` pelo caminho externo completo;
9. expõe o frontend via Traefik quando o projeto é do tipo `static`;
10. remove o worktree mesmo em caso de erro.

Os projetos são declarados em `deploy/projects.json`. Consulte [doc/deploy.md](doc/deploy.md) para registrar aplicações externas.
Os caminhos apontados em `path` podem ser absolutos ou relativos ao arquivo de configuração, então qualquer aplicação em qualquer diretório continua válida.

### Contrato de uma API

Uma aplicação `container` precisa fornecer um Dockerfile e um documento OpenAPI
3.0/3.1 em `swagger.json`. O contrato deve declarar `GET /health` público, sem
autenticação, com resposta `200`. Esse endpoint também deve ser usado nas probes
de readiness e liveness do Deployment.

Antes do primeiro deploy, o namespace, o Deployment e o Service precisam existir.
O Ingress não é escrito pela aplicação: o bootstrap lê o `swagger.json` e reconcilia
as rotas e métodos no Kong. Cada API deve usar um host exclusivo como
`orders.api.localhost`; `api.localhost` permanece reservado ao exemplo padrão.

Veja o passo a passo completo e os manifests copiáveis em
[doc/container-api-tutorial.md](doc/container-api-tutorial.md).

## Remover o ambiente

```bash
go run ./bootstrap down
```

Esse comando remove o cluster `cloudlabs` e o container `cloudlabs-registry`. As imagens armazenadas no registry local também são descartadas.

## Estrutura

- `bootstrap/`: CLI responsável pelo ciclo de vida da plataforma
- `deploy/`: configuração dos projetos implantáveis
- `pipeline/`: módulo Dagger reutilizável baseado em Dockerfile
- `platform/`: manifests e values Helm desacoplados das aplicações
- `platform/storage/`: SeaweedFS local exposto no `up`
- `default-apps/containers/default-service/`: aplicação descartável usada para validar a plataforma
- `default-apps/frontend/`: frontend React mínimo para deploy estático
- `default-frontend.localhost`: host padrão do frontend estático de exemplo
- `doc/`: documentação complementar
