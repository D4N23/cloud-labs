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

## Remover o ambiente

```bash
go run ./bootstrap down
```

Esse comando remove o cluster `cloudlabs` e o container `cloudlabs-registry`. As imagens armazenadas no registry local também são descartadas.

## Estrutura

- `bootstrap/`: CLI responsável pelo ciclo de vida da plataforma
- `platform/`: manifests e values Helm desacoplados das aplicações
- `default-service/`: aplicação descartável usada para validar a plataforma
- `doc/`: documentação complementar
