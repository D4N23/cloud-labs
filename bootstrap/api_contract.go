package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	mandatoryHealthPath = "/health"
	apiRouteLabel       = "cloud-labs.dev/project"
)

var apiHealthHTTPClient = &http.Client{Timeout: 5 * time.Second}

var dnsLabelPattern = regexp.MustCompile(`^[a-z0-9](?:[-a-z0-9]*[a-z0-9])?$`)

var openAPIMethods = []string{
	http.MethodGet,
	http.MethodPut,
	http.MethodPost,
	http.MethodDelete,
	http.MethodOptions,
	http.MethodHead,
	http.MethodPatch,
	http.MethodTrace,
}

type apiContract struct {
	Routes []apiRoute
}

type apiRoute struct {
	Path    string
	Methods []string
}

type openAPIDocument struct {
	OpenAPI  string                     `json:"openapi"`
	Info     openAPIInfo                `json:"info"`
	Paths    map[string]json.RawMessage `json:"paths"`
	Security []map[string][]string      `json:"security,omitempty"`
}

type openAPIInfo struct {
	Title   string `json:"title"`
	Version string `json:"version"`
}

type openAPIOperation struct {
	Expose    *bool                      `json:"x-cloud-labs-expose,omitempty"`
	Responses map[string]json.RawMessage `json:"responses"`
	Security  *[]map[string][]string     `json:"security,omitempty"`
}

func validateAPIConfig(config deployConfig) error {
	openAPIPath := filepath.Clean(filepath.FromSlash(config.Contract.OpenAPI))
	if filepath.IsAbs(openAPIPath) || openAPIPath == ".." || strings.HasPrefix(openAPIPath, ".."+string(filepath.Separator)) {
		return fmt.Errorf("contract.openapi deve apontar para um arquivo dentro do projeto")
	}
	host := config.Exposure.Host
	if host != "api.localhost" && !strings.HasSuffix(host, ".api.localhost") {
		return fmt.Errorf("exposure.host deve ser api.localhost ou terminar em .api.localhost")
	}
	if host != "api.localhost" {
		prefix := strings.TrimSuffix(host, ".api.localhost")
		if prefix == "" || strings.Contains(prefix, ".") {
			return fmt.Errorf("exposure.host deve ter um único prefixo antes de .api.localhost")
		}
	}
	for _, label := range strings.Split(strings.TrimSuffix(host, ".localhost"), ".") {
		if !dnsLabelPattern.MatchString(label) {
			return fmt.Errorf("exposure.host %q é inválido", host)
		}
	}
	if !dnsLabelPattern.MatchString(config.Exposure.Service) {
		return fmt.Errorf("exposure.service %q deve ser um nome DNS Kubernetes válido", config.Exposure.Service)
	}
	if config.Exposure.ServicePort > 65535 {
		return fmt.Errorf("exposure.servicePort deve estar entre 1 e 65535")
	}
	return nil
}

func (a app) loadAPIContract(current *deployment) error {
	contractPath := filepath.Join(deploymentSourcePath(current), filepath.FromSlash(current.config.Deploy.Contract.OpenAPI))
	contract, err := readAPIContract(contractPath)
	if err != nil {
		return fmt.Errorf("contrato da API %s: %w", contractPath, err)
	}
	current.apiContract = contract
	return nil
}

func deploymentSourcePath(current *deployment) string {
	if current.worktree != "" {
		return filepath.Join(current.worktree, current.projectRel)
	}
	return current.projectPath
}

func readAPIContract(path string) (*apiContract, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var document openAPIDocument
	if err := json.Unmarshal(content, &document); err != nil {
		return nil, fmt.Errorf("JSON inválido: %w", err)
	}
	if !strings.HasPrefix(document.OpenAPI, "3.0.") && !strings.HasPrefix(document.OpenAPI, "3.1.") {
		return nil, fmt.Errorf("openapi deve usar a versão 3.0.x ou 3.1.x, recebido %q", document.OpenAPI)
	}
	if strings.TrimSpace(document.Info.Title) == "" || strings.TrimSpace(document.Info.Version) == "" {
		return nil, fmt.Errorf("info.title e info.version são obrigatórios")
	}
	if len(document.Paths) == 0 {
		return nil, fmt.Errorf("paths deve declarar ao menos uma rota")
	}

	paths := make([]string, 0, len(document.Paths))
	for path := range document.Paths {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	contract := &apiContract{}
	healthFound := false
	for _, path := range paths {
		if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#") {
			return nil, fmt.Errorf("path %q deve começar com / e não pode conter query ou fragmento", path)
		}
		if _, _, err := kongIngressPath(path); err != nil {
			return nil, err
		}
		var pathItem map[string]json.RawMessage
		if err := json.Unmarshal(document.Paths[path], &pathItem); err != nil {
			return nil, fmt.Errorf("path %q inválido: %w", path, err)
		}

		var methods []string
		for _, method := range openAPIMethods {
			raw, found := pathItem[strings.ToLower(method)]
			if !found {
				continue
			}
			var operation openAPIOperation
			if err := json.Unmarshal(raw, &operation); err != nil {
				return nil, fmt.Errorf("operação %s %s inválida: %w", method, path, err)
			}
			if len(operation.Responses) == 0 {
				return nil, fmt.Errorf("operação %s %s deve declarar responses", method, path)
			}
			if operation.Expose != nil && !*operation.Expose {
				continue
			}
			methods = append(methods, method)
			if path == mandatoryHealthPath && method == http.MethodGet {
				if _, found := operation.Responses["200"]; !found {
					return nil, fmt.Errorf("GET %s deve declarar uma resposta 200", mandatoryHealthPath)
				}
				if operation.Security != nil && len(*operation.Security) > 0 {
					return nil, fmt.Errorf("GET %s não pode exigir autenticação", mandatoryHealthPath)
				}
				if len(document.Security) > 0 && operation.Security == nil {
					return nil, fmt.Errorf("GET %s deve declarar security: [] para sobrescrever a segurança global", mandatoryHealthPath)
				}
				healthFound = true
			}
		}
		if len(methods) > 0 {
			contract.Routes = append(contract.Routes, apiRoute{Path: path, Methods: methods})
		}
	}
	if !healthFound {
		return nil, fmt.Errorf("GET %s público com resposta 200 é obrigatório", mandatoryHealthPath)
	}
	return contract, nil
}

func (a app) provisionAPIRoutes(ctx context.Context, current *deployment) error {
	if current.apiContract == nil {
		return fmt.Errorf("contrato OpenAPI não carregado")
	}
	manifest, desiredNames, err := renderAPIRoutesManifest(current)
	if err != nil {
		return err
	}
	manifestPath := filepath.Join(current.tempRoot, "api-routes.json")
	if err := os.WriteFile(manifestPath, manifest, 0o600); err != nil {
		return err
	}
	if _, err := a.run.Run(ctx, "kubectl", "apply", "-f", manifestPath); err != nil {
		return err
	}
	return a.removeStaleAPIRoutes(ctx, current, desiredNames)
}

func renderAPIRoutesManifest(current *deployment) ([]byte, map[string]struct{}, error) {
	projectLabel := kubernetesLabelValue(current.name)
	items := make([]any, 0, len(current.apiContract.Routes))
	desiredNames := make(map[string]struct{}, len(current.apiContract.Routes))
	for _, route := range current.apiContract.Routes {
		path, pathType, err := kongIngressPath(route.Path)
		if err != nil {
			return nil, nil, err
		}
		name := apiRouteResourceName(current.name, route.Path)
		desiredNames[name] = struct{}{}
		items = append(items, map[string]any{
			"apiVersion": "networking.k8s.io/v1",
			"kind":       "Ingress",
			"metadata": map[string]any{
				"name":      name,
				"namespace": current.config.Deploy.Namespace,
				"labels": map[string]string{
					"app.kubernetes.io/managed-by": "cloud-labs",
					apiRouteLabel:                  projectLabel,
				},
				"annotations": map[string]string{
					"konghq.com/methods":    strings.Join(route.Methods, ","),
					"konghq.com/strip-path": "false",
				},
			},
			"spec": map[string]any{
				"ingressClassName": "kong",
				"rules": []any{map[string]any{
					"host": current.config.Deploy.Exposure.Host,
					"http": map[string]any{
						"paths": []any{map[string]any{
							"path":     path,
							"pathType": pathType,
							"backend": map[string]any{
								"service": map[string]any{
									"name": current.config.Deploy.Exposure.Service,
									"port": map[string]any{"number": current.config.Deploy.Exposure.ServicePort},
								},
							},
						}},
					},
				}},
			},
		})
	}
	manifest, err := json.MarshalIndent(map[string]any{
		"apiVersion": "v1",
		"kind":       "List",
		"items":      items,
	}, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	return append(manifest, '\n'), desiredNames, nil
}

func (a app) removeStaleAPIRoutes(ctx context.Context, current *deployment, desired map[string]struct{}) error {
	selector := apiRouteLabel + "=" + kubernetesLabelValue(current.name)
	output, err := a.run.Run(ctx, "kubectl", "get", "ingress", "--namespace", current.config.Deploy.Namespace, "--selector", selector, "--output", `jsonpath={range .items[*]}{.metadata.name}{"\n"}{end}`)
	if err != nil {
		return err
	}
	for _, name := range strings.Fields(output) {
		if _, keep := desired[name]; keep {
			continue
		}
		if _, err := a.run.Run(ctx, "kubectl", "delete", "ingress", name, "--namespace", current.config.Deploy.Namespace); err != nil {
			return err
		}
	}
	return nil
}

func kongIngressPath(openAPIPath string) (string, string, error) {
	if !strings.Contains(openAPIPath, "{") && !strings.Contains(openAPIPath, "}") {
		return openAPIPath, "Exact", nil
	}
	var expression strings.Builder
	expression.WriteString("^")
	for offset := 0; offset < len(openAPIPath); {
		open := strings.IndexByte(openAPIPath[offset:], '{')
		close := strings.IndexByte(openAPIPath[offset:], '}')
		if close >= 0 && (open < 0 || close < open) {
			return "", "", fmt.Errorf("path OpenAPI %q possui parâmetro malformado", openAPIPath)
		}
		if open < 0 {
			expression.WriteString(regexp.QuoteMeta(openAPIPath[offset:]))
			break
		}
		open += offset
		expression.WriteString(regexp.QuoteMeta(openAPIPath[offset:open]))
		end := strings.IndexByte(openAPIPath[open+1:], '}')
		if end < 0 {
			return "", "", fmt.Errorf("path OpenAPI %q possui parâmetro sem fechamento", openAPIPath)
		}
		end += open + 1
		parameter := openAPIPath[open+1 : end]
		if parameter == "" || strings.ContainsAny(parameter, "/{}") {
			return "", "", fmt.Errorf("path OpenAPI %q possui parâmetro inválido", openAPIPath)
		}
		expression.WriteString("[^/]+")
		offset = end + 1
	}
	expression.WriteString("$")
	return "/~" + expression.String(), "ImplementationSpecific", nil
}

func apiRouteResourceName(project, path string) string {
	base := kubernetesLabelValue(project)
	sum := sha256.Sum256([]byte(path))
	return trimDNSLabel(base, 48) + "-route-" + hex.EncodeToString(sum[:5])
}

func kubernetesLabelValue(value string) string {
	value = strings.ToLower(value)
	value = regexp.MustCompile(`[^a-z0-9.-]+`).ReplaceAllString(value, "-")
	value = strings.Trim(value, "-.")
	if value == "" {
		value = "application"
	}
	if len(value) <= 63 {
		return value
	}
	sum := sha256.Sum256([]byte(value))
	return trimDNSLabel(value, 52) + "-" + hex.EncodeToString(sum[:5])
}

func trimDNSLabel(value string, limit int) string {
	if len(value) > limit {
		value = value[:limit]
	}
	value = strings.Trim(value, "-.")
	if value == "" {
		return "application"
	}
	return value
}

func (a app) validateAPIHealth(ctx context.Context, current *deployment) error {
	endpoint := "http://" + current.config.Deploy.Exposure.Host + mandatoryHealthPath
	deadline := time.Now().Add(30 * time.Second)
	var lastErr error
	for {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		response, err := apiHealthHTTPClient.Do(request)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4<<10))
			response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return nil
			}
			lastErr = fmt.Errorf("status HTTP %d", response.StatusCode)
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("GET %s não ficou saudável em 30s: %w", endpoint, lastErr)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
