# Cloud Labs

Plataforma Kubernetes local e reutilizável, baseada em Kind, para validar o fluxo:

```text
Client -> Traefik -> Kong -> Istio Ambient/Waypoint -> Service -> Pod
```

O bootstrap instala o cluster, gateway, mesh e stack de observabilidade usando os manifests e values mantidos em `platform/`.

## Pré-requisitos

- Docker com o daemon em execução
- Kind
- kubectl
- Helm
- Dagger CLI para executar `cloud-labs deploy`
- Go 1.26 ou superior para executar a partir do código-fonte

Valide o ambiente sem alterar o cluster:

```bash
go run ./bootstrap check
```

## Subir a plataforma

```bash
go run ./bootstrap up
```

O comando é idempotente: execuções posteriores atualizam os releases Helm, reaplicam os manifests e publicam uma nova imagem `localhost:5001/default-service:v1`.

Também é possível compilar um binário:

```bash
go build -o cloud-labs ./bootstrap
./cloud-labs up
```

Ao concluir, os serviços ficam disponíveis diretamente no host, sem `port-forward`:

- API: `http://api.localhost/health`
- Grafana: `http://grafana.localhost`
- Prometheus: `http://prometheus.localhost`
- Jaeger: `http://jaeger.localhost`
- Traefik: `http://traefik.localhost/dashboard/`

Os endereços `*.localhost` são resolvidos pelo próprio sistema para `127.0.0.1`. O Kind publica as portas somente na interface local da máquina.

## Deploy local com Dagger

O MVP de CI/CD executa aplicações containerizadas a partir da branch configurada, sem trocar a branch ou alterar o working tree do desenvolvedor:

```bash
go run ./bootstrap deploy default-service
```

Ou, usando o binário compilado:

```bash
./cloud-labs deploy default-service
```

O fluxo:

1. resolve a branch configurada para um SHA;
2. cria um Git worktree temporário em modo detached;
3. executa o Dockerfile com Dagger;
4. carrega e publica `localhost:5001/<projeto>:<short-sha>`;
5. atualiza a imagem do Deployment;
6. valida o rollout por no máximo 90 segundos;
7. remove o worktree mesmo em caso de erro.

Os projetos são declarados em `deploy/projects.json`. Consulte [doc/deploy.md](doc/deploy.md) para registrar aplicações externas.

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
- `default-service/`: aplicação descartável usada para validar a plataforma
- `doc/`: documentação complementar
