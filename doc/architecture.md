# Arquitetura do Cloud Labs

## Visão geral

O Cloud Labs é um laboratório Kubernetes local, criado sobre Docker e Kind. A
CLI Go em `bootstrap/` é o plano de controle do ambiente: valida dependências,
cria ou remove a infraestrutura e executa o deploy genérico. O Dockerfile é o
contrato de build, portanto a plataforma não depende da linguagem usada pelas
aplicações.

Há dois caminhos de publicação e execução:

- aplicações `container` geram uma imagem, publicam no registry local e rodam
  em um `Deployment` Kubernetes já existente;
- aplicações `static` geram um estágio de artefato, publicam seus arquivos em
  um bucket S3-compatible e são servidas diretamente por Traefik e SeaweedFS.

Os componentes em `default-apps/` são apenas consumidores de exemplo. Eles não
fazem parte da plataforma e não restringem projetos externos cadastrados em
`deploy/projects.json` ou em outro arquivo informado com `--config`.

## Desenho arquitetural

```mermaid
flowchart TB
    user[Usuário / navegador]
    developer[Desenvolvedor]

    subgraph host[Host local]
        direction TB
        cli[CLI Go<br/>check · up · down · deploy]
        config[projects.json<br/>contrato de deploy]
        openapi[swagger.json<br/>rotas públicas + health]
        git[Repositório Git<br/>branch local]
        dagger[Dagger + Dockerfile<br/>build reutilizável]
        docker[Docker daemon]
        registry[Registry local<br/>localhost:5001]

        subgraph kind[Cluster Kind cloudlabs]
            direction TB

            subgraph edge[namespace platform]
                traefik[Traefik<br/>entrada HTTP :80/:443]
            end

            subgraph gateway[namespace gateway]
                kong[Kong<br/>API Gateway]
            end

            subgraph apps[namespace applications · Istio Ambient]
                waypoint[Waypoint<br/>proxy L7 / telemetria]
                service[Services Kubernetes]
                pods[Pods de aplicações<br/>ex.: default-service ×2]
            end

            subgraph mesh[namespace istio-system]
                istiod[istiod<br/>plano de controle]
                cni[Istio CNI]
                ztunnel[ztunnel<br/>dataplane L4]
            end

            subgraph storage[namespace storage]
                seaweed[SeaweedFS mini<br/>S3 + Filer + Admin]
                ephemeral[(emptyDir<br/>dados efêmeros)]
            end

            subgraph monitoring[namespace monitoring]
                prometheus[Prometheus<br/>métricas · retenção 6h]
                grafana[Grafana<br/>visualização]
                alloy[Alloy<br/>coleta de logs]
                loki[Loki monolítico<br/>logs]
                otel[OTel Collector<br/>somente traces]
                jaeger[Jaeger<br/>traces]
            end
        end
    end

    developer --> cli
    config --> cli
    openapi --> cli
    git --> cli
    cli --> dagger
    dagger --> docker
    docker --> registry
    cli -->|kubectl / Helm / Kind| kind

    user -->|*.localhost| traefik
    traefik -->|api.localhost| kong
    kong -->|rotas geradas do OpenAPI| waypoint
    waypoint --> service
    service --> pods
    ztunnel -. dataplane ambient .- waypoint
    istiod -. configuração .-> waypoint
    istiod -. configuração .-> ztunnel
    cni -. prepara rede dos nós .-> ztunnel

    registry -->|pull de imagem| pods

    traefik -->|site estático e UIs| seaweed
    cli -->|HTTP S3 + SigV4<br/>upload estático| seaweed
    seaweed --> ephemeral

    waypoint -->|/stats/prometheus| prometheus
    waypoint -->|OTLP traces| otel
    otel --> jaeger
    pods -->|stdout / stderr| alloy
    alloy --> loki
    prometheus --> grafana
    loki --> grafana
    traefik -->|dashboards locais| grafana
    traefik --> prometheus
    traefik --> jaeger
```

O limite externo do desenho é o host local. A API Kubernetes (`6443`), as portas
HTTP (`80` e `443`) e o S3 (`8333`) são mapeados pelo Kind para `127.0.0.1`.
O registry usa a porta `5001` do host e é conectado à rede Docker `kind`; dentro
dos nós, o containerd resolve `localhost:5001` para
`cloudlabs-registry:5000`.

## Fluxos em tempo de execução

### API containerizada

```mermaid
sequenceDiagram
    participant C as Cliente
    participant T as Traefik
    participant K as Kong
    participant W as Istio Waypoint
    participant S as Service
    participant P as Pod
    participant O as OTel Collector
    participant J as Jaeger

    C->>T: GET api.localhost/health
    T->>K: Ingress Traefik
    K->>W: rota do Ingress Kong
    W->>S: tráfego L7 na mesh ambient
    S->>P: HTTP :8080
    P-->>S: resposta
    S-->>W: resposta
    W-->>K: resposta
    K-->>T: resposta
    T-->>C: resposta
    W-->>O: trace OTLP (amostragem 100%)
    O-->>J: exportação OTLP
```

Somente o namespace `applications` é inscrito automaticamente na mesh, por meio
dos labels `istio.io/dataplane-mode=ambient` e
`istio.io/use-waypoint=waypoint`. Aplicações em outros namespaces não recebem
esse comportamento implicitamente.

### Frontend estático

```mermaid
sequenceDiagram
    participant B as Navegador
    participant T as Traefik
    participant S as SeaweedFS S3

    B->>T: GET default-frontend.localhost/
    T->>T: reescreve para /bucket/prefix/index.html
    T->>S: GET do objeto
    S-->>T: arquivo + Content-Type
    T-->>B: HTML, JavaScript ou CSS
```

Esse caminho não passa por Kong, pelo Istio nem pelo registry Docker. A leitura
dos objetos recebe política pública limitada a `s3:GetObject`; o upload é
assinado com SigV4.

## Fluxos de entrega

```mermaid
flowchart LR
    cfg[projects.json] --> cli[cloud-labs deploy]
    spec[swagger.json<br/>GET /health obrigatório] --> cli
    repo[Projeto em repositório Git] --> wt[Worktree detached<br/>no commit da branch]
    cli --> wt
    wt --> build[Dagger<br/>DockerBuild]

    build -->|type: container| image[Tarball de imagem]
    image --> load[Docker load + tag]
    load --> registry[Registry local]
    registry --> update[kubectl set image]
    update --> rollout[rollout status<br/>até 90 s]
    rollout --> routes[Ingresses Kong<br/>paths + métodos do OpenAPI]
    routes --> health[GET /health externo<br/>HTTP 200 em até 30 s]

    build -->|type: static<br/>artifactTarget| artifact[Arquivos em /artifact]
    artifact --> upload[Uploader S3 em Go<br/>SigV4 + Content-Type]
    upload --> bucket[Bucket S3-compatible]
    bucket --> route[IngressRoute + Middleware<br/>no Traefik]
```

No fluxo `container`, namespace, `Deployment` e `Service` precisam existir
previamente. O bootstrap atualiza a imagem e reconcilia os Ingresses do Kong a
partir do OpenAPI, inclusive removendo rotas gerenciadas que saíram do contrato.
No fluxo `static`, o bootstrap cria o bucket quando necessário, publica os
objetos e cria ou atualiza a exposição HTTP.

Durante `up`, os exemplos usam uma variação simplificada: o `default-service` é
buildado diretamente com Docker e publicado como `v1`, mas seu OpenAPI, suas
rotas e seu health seguem o mesmo contrato; o `default-frontend` é buildado
diretamente com Docker, extraído e enviado ao SeaweedFS. Assim, `up` não depende
de Git nem de Dagger.

## Responsabilidades e limites

| Área | Responsabilidade atual | Fora do escopo atual |
| --- | --- | --- |
| `bootstrap/` | Ciclo de vida local e orquestração de deploy | Operador Kubernetes ou controlador contínuo |
| `platform/` | Infraestrutura e configuração dos componentes | Aplicações de negócio |
| `pipeline/` | Build genérico baseado em Dockerfile | SDK obrigatório por linguagem |
| Registry | Imagens de aplicações `container` | Artefatos de frontend estático |
| SeaweedFS | Object store e serving estático local | Durabilidade garantida, CDN ou storage externo servido pelo cluster |
| Istio Ambient | Dataplane e telemetria do namespace `applications` | Inscrição automática de qualquer namespace |
| Observabilidade | Métricas, logs e traces para inspeção local | Retenção, autenticação e alta disponibilidade de produção |

## Decisões e restrições importantes

- O ambiente é um laboratório local, não uma topologia de produção.
- Traefik é a única borda HTTP; Kong participa somente do caminho das APIs.
- PostgreSQL, Redis e Kafka possuem apenas placeholders vazios e não são
  instalados pelo bootstrap.
- SeaweedFS usa uma réplica com `emptyDir`; recriar o pod pode apagar os dados.
- O OTel Collector processa apenas traces. Métricas vão diretamente para o
  Prometheus e logs são coletados pelo Alloy e enviados ao Loki.
- A exposição de um upload em S3 externo ainda aponta para o Service SeaweedFS
  interno; servir o conteúdo a partir desse backend externo não está
  implementado.
- Não há autenticação ou TLS de produção para dashboards, UIs e storage. O
  acesso deve permanecer restrito ao loopback do host.
