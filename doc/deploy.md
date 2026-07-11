# Deploy local com Dagger

O comando `cloud-labs deploy` implementa o MVP de CI/CD para aplicações do tipo `container`. A aplicação pode usar qualquer linguagem; seu único contrato de build com a plataforma é um Dockerfile.

## Dependências

- Plataforma criada com `cloud-labs up`
- Docker
- Git
- kubectl
- [Dagger CLI](https://docs.dagger.io/install/)

O módulo em `pipeline/` fixa a versão de engine usada pelo projeto.

## Configuração

Os projetos ficam em `deploy/projects.json`:

```json
{
  "projects": {
    "customer-service": {
      "path": "/home/user/projects/customer-service",
      "git": {
        "deployBranch": "release"
      },
      "deploy": {
        "type": "container",
        "namespace": "applications",
        "deployment": "customer-service",
        "container": "customer-service",
        "image": "localhost:5001/customer-service",
        "dockerfile": "Dockerfile"
      }
    }
  }
}
```

Campos:

- `path`: diretório do projeto. Pode ser absoluto, começar com `~/` ou ser relativo ao arquivo de configuração.
- `git.deployBranch`: branch ou referência Git usada no deploy.
- `deploy.type`: somente `container` no MVP.
- `namespace`: namespace Kubernetes do Deployment.
- `deployment`: nome do Deployment Kubernetes existente.
- `container`: nome do container dentro do Deployment.
- `image`: repositório sem tag no registry local.
- `dockerfile`: caminho do Dockerfile relativo ao projeto; o padrão é `Dockerfile`.

É possível usar outro arquivo:

```bash
cloud-labs deploy --config /caminho/projects.json customer-service
```

## Execução

```bash
cloud-labs deploy customer-service
```

O CLI resolve o commit da branch configurada e usa os primeiros sete caracteres como tag imutável:

```text
localhost:5001/customer-service:a84f27c
```

O worktree principal não recebe `checkout`, `stash` ou alterações. O build acontece em um worktree temporário detached e o cleanup é executado tanto em sucesso quanto em falha.

O Dagger produz um tarball Docker/OCI a partir do Dockerfile. O CLI carrega esse resultado no Docker local, publica no registry e atualiza o Deployment com `kubectl set image`. O rollout possui limite de 90 segundos para não bloquear indefinidamente.

## Limites do MVP

- O Deployment e os demais manifests Kubernetes já devem existir.
- Somente o registry local `localhost:5001` é suportado.
- Não há fetch automático da branch remota; a referência configurada deve existir no repositório local.
- Deploy de frontend estático ainda não está implementado.
