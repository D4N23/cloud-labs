# Deploy local com Dagger

O comando `cloud-labs deploy` implementa o MVP de CI/CD para dois tipos de projeto:

- `container`, para aplicações que publicam imagem no registry local;
- `static`, para frontends ou outros artefatos estáticos publicados em um object store S3-compatible como o SeaweedFS.

A aplicação pode usar qualquer linguagem; o contrato de build continua sendo o Dockerfile. Os exemplos em `default-apps/` servem só para validar o laboratório, mas qualquer aplicação em qualquer diretório continua válida via `path`.

Durante `cloud-labs up`, os dois exemplos são colocados no ar automaticamente: o `default-service` é instalado no Kubernetes e o `default-frontend` é publicado no SeaweedFS e exposto em `http://default-frontend.localhost`. Os demais projetos continuam sendo implantados sob demanda com `cloud-labs deploy <projeto>`.

## Dependências

- Plataforma criada com `cloud-labs up`
- Docker
- Git
- [Dagger CLI](https://docs.dagger.io/install/)
- `kubectl`

O módulo em `pipeline/` fixa a versão de engine usada pelo projeto.

## Configuração

Os projetos ficam em `deploy/projects.json`:

```json
{
  "projects": {
    "default-service": {
      "path": "../default-apps/containers/default-service",
      "git": {
        "deployBranch": "main"
      },
      "deploy": {
        "type": "container",
        "namespace": "applications",
        "deployment": "default-service",
        "container": "default-service",
        "image": "localhost:5001/default-service",
        "dockerfile": "Dockerfile",
        "contract": {
          "openapi": "swagger.json"
        },
        "exposure": {
          "host": "api.localhost",
          "service": "default-service",
          "servicePort": 80
        }
      }
    },
    "default-frontend": {
      "path": "../default-apps/frontend",
      "git": {
        "deployBranch": "main"
      },
      "deploy": {
        "type": "static",
        "dockerfile": "Dockerfile",
        "artifactTarget": "artifact",
        "storage": {
          "type": "s3",
          "bucket": "default-frontend"
        },
        "exposure": {
          "host": "default-frontend.localhost"
        }
      }
    }
  }
}
```

Campos comuns:

- `path`: diretório do projeto. Pode ser absoluto, começar com `~/` ou ser relativo ao arquivo de configuração.
- `git.deployBranch`: branch ou referência Git usada no deploy.
- `deploy.type`: `container` ou `static`.
- `dockerfile`: caminho do Dockerfile relativo ao projeto; o padrão é `Dockerfile`.

Campos do tipo `container`:

- `namespace`: namespace Kubernetes do Deployment.
- `deployment`: nome do Deployment Kubernetes existente.
- `container`: nome do container dentro do Deployment.
- `image`: repositório sem tag no registry local.
- `contract.openapi`: documento JSON OpenAPI 3.0.x ou 3.1.x relativo ao projeto.
- `exposure.host`: host público da API. Use `api.localhost` para o exemplo padrão
  ou um host exclusivo com um único prefixo, como `orders.api.localhost`.
- `exposure.service`: Service Kubernetes que recebe as rotas geradas.
- `exposure.servicePort`: porta numérica desse Service.

O documento OpenAPI é a fonte de verdade das rotas públicas. Toda operação é
exposta por padrão; use `"x-cloud-labs-expose": false` para manter uma operação
fora do Kong. Paths parametrizados, como `/customers/{id}`, são convertidos em
rotas regex e cada rota limita os métodos HTTP aceitos.

Toda API deve declarar `GET /health`, público e com resposta `200`. O deploy é
interrompido antes do build se o contrato estiver ausente ou inválido. Depois do
rollout e da reconciliação do Kong, o bootstrap exige HTTP 200 desse endpoint em
até 30 segundos.

Campos do tipo `static`:

- `artifactTarget`: estágio do Dockerfile que expõe os arquivos prontos para publicação.
- `storage.type`: atualmente `s3`.
- `storage.bucket`: bucket de destino no object store.
- `storage.prefix`: prefixo opcional dentro do bucket.
- `storage.endpoint`: opcional; também pode ser passado via variável de ambiente.
- `exposure.host`: host exposto pelo Traefik. Se omitido, o padrão é `<project>.localhost`.
- `exposure.path`: prefixo opcional da rota. Se omitido, o padrão é `/`.

## SeaweedFS

Para publicar em um bucket SeaweedFS, o bootstrap usa por padrão as credenciais locais `admin` / `admin123`. O `cloud-labs up` expõe o S3 local em `http://localhost:8333`; o deploy conversa com esse endpoint diretamente, sem depender de imagem auxiliar.

Se quiser apontar para outro object store S3-compatible, sobrescreva as variáveis:

```bash
export CLOUD_LABS_S3_ACCESS_KEY_ID="..."
export CLOUD_LABS_S3_SECRET_ACCESS_KEY="..."
export CLOUD_LABS_S3_REGION="us-east-1"
export CLOUD_LABS_S3_ENDPOINT="https://..."
```

O bootstrap usa chamadas HTTP assinadas com SigV4 para criar o bucket, aplicar uma política de leitura pública (`s3:GetObject`) e publicar os objetos em `s3://<bucket>/`. Cada objeto recebe seu `Content-Type` no upload (por exemplo, `.js` como `text/javascript` e `.css` como `text/css`), para que o navegador possa carregar módulos ES corretamente. Essa política não concede escrita ou remoção anônima; ela é necessária para que o Traefik entregue os arquivos sem enviar credenciais S3 ao navegador.

## Inspecionando arquivos estáticos

O endpoint S3 local é `http://localhost:8333`. Depois de publicado, um objeto conhecido pode ser aberto diretamente, por exemplo:

```bash
curl -I http://localhost:8333/default-frontend/index.html
```

Para listar os objetos do bucket, use uma CLI S3 instalada no host — não é necessário subir um container auxiliar:

```bash
AWS_ACCESS_KEY_ID=admin \
AWS_SECRET_ACCESS_KEY=admin123 \
AWS_DEFAULT_REGION=us-east-1 \
aws --endpoint-url http://localhost:8333 s3 ls s3://default-frontend --recursive
```

O acesso normal do navegador continua passando pelo Traefik em `http://default-frontend.localhost`; ele apenas roteia o pedido para o objeto correspondente no SeaweedFS.
Depois do upload, o bootstrap cria as regras de exposição por projeto e publica o frontend em um host próprio no Traefik, apontando direto para o SeaweedFS.

As interfaces do SeaweedFS também ficam disponíveis pelo Traefik:

- File UI: `http://seaweedfs-files.localhost`
- Admin UI: `http://seaweedfs-admin.localhost`

Elas são serviços internos do cluster, expostos pelo Kind somente em `127.0.0.1` no laboratório local.

## Execução

Deploy de container:

```bash
cloud-labs deploy default-service
```

Deploy estático:

```bash
cloud-labs deploy default-frontend
```

É possível usar outro arquivo:

```bash
cloud-labs deploy --config /caminho/projects.json default-service
```

O CLI resolve o commit da branch configurada e usa os primeiros sete caracteres como tag imutável. O worktree principal não recebe `checkout`, `stash` ou alterações.

O fluxo de `container`:

1. resolve a branch configurada para um SHA;
2. cria um Git worktree temporário em modo detached;
3. valida o OpenAPI e o contrato `GET /health`;
4. executa o Dockerfile com Dagger;
5. carrega e publica `localhost:5001/<projeto>:<short-sha>`;
6. atualiza a imagem do Deployment;
7. valida o rollout por no máximo 90 segundos;
8. aplica no Kong as rotas e métodos públicos do OpenAPI;
9. remove rotas anteriormente gerenciadas que saíram do contrato;
10. testa `GET /health` pelo host público por até 30 segundos;
11. remove o worktree mesmo em caso de erro.

O fluxo de `static`:

1. resolve a branch configurada para um SHA;
2. cria um Git worktree temporário em modo detached;
3. executa o Dockerfile com Dagger usando o `artifactTarget`;
4. extrai os arquivos do estágio pronto para publicação;
5. envia o artefato para o bucket S3-compatible;
6. cria ou atualiza a exposição HTTP via Traefik;
7. remove o worktree mesmo em caso de erro.

## Limites do MVP

- O `container` ainda exige que namespace, Deployment e Service já existam. O
  bootstrap cria somente as rotas do Kong; ele não cria workloads ou Services.
- Somente o registry local `localhost:5001` é suportado para `container`.
- Não há fetch automático da branch remota; a referência configurada deve existir no repositório local.
- O deploy estático publica em bucket S3-compatible e cria o bucket se ele ainda não existir, mas não provisiona a infraestrutura do SeaweedFS.
- A exposição estática usa Traefik para roteamento direto ao SeaweedFS; ainda é um MVP e não cobre CDN avançada.

Para criar uma API do zero, consulte
[container-api-tutorial.md](container-api-tutorial.md).
