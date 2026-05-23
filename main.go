package main

import (
	"embed"
	"fmt"
	"log"
	"net/http"

	"dbaas-local/dbaas"
	"dbaas-local/internal/config"
)

//go:embed web/index.html
var webFS embed.FS

func main() {
	config.Load()

	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		data, _ := webFS.ReadFile("web/index.html")
		w.Write(data)
	})

	http.HandleFunc("/api/dbaas/provision", dbaas.HandleProvisionDB)
	http.HandleFunc("/api/dbaas/instances", dbaas.HandleListDBInstances)
	http.HandleFunc("/api/dbaas/instances/", dbaas.HandleInstanceAction)
	http.HandleFunc("/api/dbaas/activity", dbaas.HandleDBActivityLog)

	fmt.Println("DBaaS Local corriendo en http://localhost:8091")
	log.Fatal(http.ListenAndServe(":8091", nil))
}
