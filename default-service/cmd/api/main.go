package main

import (
	"encoding/json"
	"log"
	"net/http"
)

type HealthResponse struct {
	Status string `json:"status"`
}

type defaultResponse struct {
	Message string `json:"message"`
}

func health(w http.ResponseWriter, r *http.Request) {
	log.Println("Request")
	w.Header().Set("Content-Type", "application/json")
	log.Println("default health")
	json.NewEncoder(w).Encode(HealthResponse{
		Status: "UP",
	})
}

func listDefaults(w http.ResponseWriter, r *http.Request) {

	log.Println("Request")
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	log.Println("default List")

	w.Header().Set("Content-Type", "application/json")

	json.NewEncoder(w).Encode(defaultResponse{
		Message: "Listar clientes",
	})
}

func main() {
	http.HandleFunc("/health", health)
	http.HandleFunc("/defaults", listDefaults)
	log.Println("default Service iniciado na porta 8080")
	log.Fatal(http.ListenAndServe(":8080", nil))
}
