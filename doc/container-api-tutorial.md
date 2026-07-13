# Tutorial: publicar uma API no Cloud Labs

Este tutorial parte de uma API já implementada e mostra o contrato mínimo para
build, execução, roteamento pelo Kong e participação na mesh. A linguagem da
aplicação é livre; o Dockerfile é o contrato de build.

## 1. Estrutura mínima

```text
orders-api/
├── Dockerfile
├── swagger.json
├── k8s/
│   ├── deployment.yml
│   └── service.yml
└── código-fonte
```

Não crie um `ingress.yml`. As rotas do Kong são geradas e reconciliadas pelo
`cloud-labs deploy` a partir do `swagger.json`.

## 2. Implementar o health obrigatório

A aplicação deve atender `GET /health` sem autenticação e retornar HTTP 200
quando estiver pronta para receber tráfego. Uma resposta simples é suficiente:

```json
{"status":"UP"}
```

O mesmo endpoint será usado pelas probes Kubernetes e pelo smoke test externo do
pipeline.

## 3. Declarar a API em `swagger.json`

O arquivo deve ser JSON OpenAPI 3.0.x ou 3.1.x e conter `info.title`,
`info.version`, `paths` e respostas para cada operação:

```json
{
  "openapi": "3.0.3",
  "info": {
    "title": "Orders API",
    "version": "1.0.0"
  },
  "paths": {
    "/health": {
      "get": {
        "security": [],
        "responses": {
          "200": {
            "description": "Aplicação saudável"
          }
        }
      }
    },
    "/orders": {
      "get": {
        "responses": {
          "200": {
            "description": "Pedidos encontrados"
          }
        }
      },
      "post": {
        "responses": {
          "201": {
            "description": "Pedido criado"
          }
        }
      }
    },
    "/orders/{orderId}": {
      "get": {
        "responses": {
          "200": {
            "description": "Pedido encontrado"
          },
          "404": {
            "description": "Pedido não encontrado"
          }
        }
      }
    }
  }
}
```

O pipeline cria uma rota por path e restringe os métodos com
`konghq.com/methods`. Parâmetros como `{orderId}` são convertidos para regex que
aceitam exatamente um segmento do path.

Todas as operações são públicas por padrão. Para documentar uma operação sem
publicá-la no Kong:

```json
{
  "post": {
    "x-cloud-labs-expose": false,
    "responses": {
      "204": {
        "description": "Operação interna concluída"
      }
    }
  }
}
```

`GET /health` não pode ser marcado como interno.
Se o documento definir segurança global, a operação de health deve declarar
`"security": []` para continuar pública.

## 4. Criar o Deployment

O Deployment pode ser mantido junto da aplicação ou em outro repositório de
manifests. O nome do Deployment e do container serão referenciados pelo arquivo
de projetos:

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: orders-api
  namespace: applications
spec:
  replicas: 2
  selector:
    matchLabels:
      app: orders-api
  template:
    metadata:
      labels:
        app: orders-api
    spec:
      containers:
        - name: orders-api
          image: localhost:5001/orders-api:bootstrap
          imagePullPolicy: Always
          ports:
            - name: http
              containerPort: 8080
          readinessProbe:
            httpGet:
              path: /health
              port: http
            initialDelaySeconds: 2
            periodSeconds: 5
          livenessProbe:
            httpGet:
              path: /health
              port: http
            initialDelaySeconds: 5
            periodSeconds: 10
```

A tag inicial pode ainda não existir. O primeiro `kubectl apply` cria o recurso;
o `cloud-labs deploy` publicará uma imagem real e atualizará o container antes de
aguardar o rollout.

## 5. Criar o Service

```yaml
apiVersion: v1
kind: Service
metadata:
  name: orders-api
  namespace: applications
  annotations:
    ingress.kubernetes.io/service-upstream: "true"
spec:
  selector:
    app: orders-api
  ports:
    - name: http
      port: 80
      targetPort: http
  type: ClusterIP
```

A anotação faz o Kong encaminhar para o ClusterIP do Service, permitindo que o
tráfego siga pelo dataplane Istio Ambient e pelo Waypoint do namespace
`applications`.

## 6. Fazer a primeira instalação Kubernetes

Com a plataforma criada por `cloud-labs up`:

```bash
kubectl apply -f k8s/deployment.yml
kubectl apply -f k8s/service.yml
```

O namespace `applications` já existe e está inscrito no Istio Ambient. Usar
outro namespace exige criá-lo e configurar explicitamente sua participação na
mesh.

## 7. Registrar o projeto

Adicione o projeto em `deploy/projects.json` ou crie outro arquivo para passar
com `--config`:

```json
{
  "projects": {
    "orders-api": {
      "path": "/caminho/para/orders-api",
      "git": {
        "deployBranch": "main"
      },
      "deploy": {
        "type": "container",
        "namespace": "applications",
        "deployment": "orders-api",
        "container": "orders-api",
        "image": "localhost:5001/orders-api",
        "dockerfile": "Dockerfile",
        "contract": {
          "openapi": "swagger.json"
        },
        "exposure": {
          "host": "orders.api.localhost",
          "service": "orders-api",
          "servicePort": 80
        }
      }
    }
  }
}
```

Cada API deve usar um host próprio com um único prefixo antes de
`.api.localhost`. Isso permite que todos os serviços mantenham seu próprio
`GET /health` sem colisão. `api.localhost` permanece reservado para o
`default-service`.

O path pode apontar para qualquer diretório. A referência `git.deployBranch`
precisa existir localmente; o pipeline não executa fetch automático.

## 8. Executar o deploy

```bash
go run ./bootstrap deploy --config /caminho/projects.json orders-api
```

O pipeline:

1. cria um worktree no commit configurado;
2. valida `swagger.json` e `GET /health`;
3. builda o Dockerfile com Dagger;
4. publica a imagem no registry local;
5. atualiza e aguarda o Deployment;
6. aplica as rotas gerenciadas pelo Kong;
7. remove rotas antigas que saíram do OpenAPI;
8. exige HTTP 200 de `http://orders.api.localhost/health` em até 30 segundos.

## 9. Testar e inspecionar

```bash
curl -i http://orders.api.localhost/health
curl -i http://orders.api.localhost/orders
kubectl get ingress -n applications \
  -l cloud-labs.dev/project=orders-api
kubectl logs -n applications -l app=orders-api
```

As requisições seguem este caminho:

```text
Cliente → Traefik → Kong → Istio Ambient/Waypoint → Service → Pod
```

Grafana, Prometheus e Jaeger continuam disponíveis nos hosts documentados no
README para inspecionar logs, métricas e traces do laboratório.
