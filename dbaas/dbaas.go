// Package dbaas implements Database as a Service provisioning over VirtualBox VMs.
package dbaas

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"dbaas-local/internal/api"
	"dbaas-local/internal/config"
	"dbaas-local/internal/sshutil"
	"dbaas-local/internal/virtualbox"
	scp "github.com/bramvdbogaerde/go-scp"
	"golang.org/x/crypto/ssh"
)

// DBInstance holds metadata for a provisioned database VM.
type DBInstance struct {
	Name      string `json:"name"`
	DBName    string `json:"dbName"`
	DBUser    string `json:"dbUser"`
	DBPass    string `json:"dbPass"`
	Engine    string `json:"engine"`
	IP        string `json:"ip"`
	Port      string `json:"port"`
	VMName    string `json:"vmName"`
	CreatedAt string `json:"createdAt"`
}

const (
	templateMariaDB    = "plantilla_mariadb"
	templatePostgreSQL = "plantilla_postgresql"
	dbInstancesFile    = "db_instances.json"
)

var (
	dbMu        sync.Mutex
	provisionMu sync.Mutex

	activityLog   []string
	activityLogMu sync.Mutex
)

// ─── Logging ──────────────────────────────────────────────────────────────────

func logActivity(format string, args ...any) {
	ts := time.Now().Format("2006-01-02 15:04:05")
	msg := fmt.Sprintf("[%s] "+format, append([]any{ts}, args...)...)
	activityLogMu.Lock()
	activityLog = append(activityLog, msg)
	if len(activityLog) > 300 {
		activityLog = activityLog[len(activityLog)-300:]
	}
	activityLogMu.Unlock()
	fmt.Println(msg)
}

// ─── Helpers ──────────────────────────────────────────────────────────────────

func generatePassword(n int) string {
	const chars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, n)
	for i := range b {
		idx, _ := rand.Int(rand.Reader, big.NewInt(int64(len(chars))))
		b[i] = chars[idx.Int64()]
	}
	return string(b)
}

func sanitize(s string) string {
	return strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			return r
		}
		return '_'
	}, s)
}

// ─── Persistence ──────────────────────────────────────────────────────────────

func loadInstances() []DBInstance {
	dbMu.Lock()
	defer dbMu.Unlock()
	data, err := os.ReadFile(dbInstancesFile)
	if err != nil {
		return []DBInstance{}
	}
	var out []DBInstance
	json.Unmarshal(data, &out)
	return out
}

func saveInstances(insts []DBInstance) {
	dbMu.Lock()
	defer dbMu.Unlock()
	data, _ := json.MarshalIndent(insts, "", "  ")
	os.WriteFile(dbInstancesFile, data, 0644)
}

// ─── Infrastructure helpers ───────────────────────────────────────────────────

func nextFreeIP() (string, error) {
	used := map[string]bool{}
	for _, i := range loadInstances() {
		used[i.IP] = true
	}
	for offset := 150; offset <= 240; offset++ {
		ip := fmt.Sprintf("%s.%d", config.Global.BaseIPPrefix, offset)
		if !used[ip] {
			return ip, nil
		}
	}
	return "", fmt.Errorf("no hay IPs libres en el rango .150–.240")
}

func templateDiskUUID(engine string) (string, error) {
	vmName := templateMariaDB
	if engine == "postgresql" {
		vmName = templatePostgreSQL
	}
	out, _ := virtualbox.RunVBoxQuiet("showvminfo", vmName, "--machinereadable")
	attachedUUID := ""
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "-ImageUUID-0-0") {
			parts := strings.SplitN(line, "=", 2)
			if len(parts) == 2 {
				attachedUUID = strings.Trim(parts[1], "\"\r\n ")
				break
			}
		}
	}
	if attachedUUID == "" {
		return "", fmt.Errorf("disco no encontrado en '%s'", vmName)
	}
	// Walk up to root disk
	current := attachedUUID
	for {
		info, _ := virtualbox.RunVBoxQuiet("showmediuminfo", current)
		isBase := false
		var parent string
		for _, line := range strings.Split(info, "\n") {
			if strings.HasPrefix(line, "Parent UUID:") {
				parent = strings.TrimSpace(strings.TrimPrefix(line, "Parent UUID:"))
				if parent == "base" {
					isBase = true
				}
			}
		}
		if isBase || parent == "" {
			return current, nil
		}
		current = parent
	}
}

func vboxFolder() string {
	out, err := virtualbox.RunVBoxQuiet("list", "systemproperties")
	if err == nil {
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, "Default machine folder:") {
				parts := strings.SplitN(line, ":", 2)
				if len(parts) == 2 {
					return strings.TrimSpace(parts[1])
				}
			}
		}
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "VirtualBox VMs")
}

func cloneDisk(templateVM, diskUUID, vmName string) (string, error) {
	vmDir := filepath.Join(vboxFolder(), vmName)
	if err := os.MkdirAll(vmDir, 0755); err != nil {
		return "", fmt.Errorf("no se pudo crear carpeta VM: %v", err)
	}
	dst := filepath.Join(vmDir, vmName+".vdi")

	virtualbox.RunVBoxQuiet("controlvm", templateVM, "poweroff")
	time.Sleep(4 * time.Second)

	out, err := virtualbox.RunVBox("clonemedium", "disk", diskUUID, dst, "--format", "VDI")
	virtualbox.RunVBoxQuiet("startvm", templateVM, "--type", "headless")

	if err != nil {
		os.Remove(dst)
		return "", fmt.Errorf("clonemedium falló: %v (%s)", err, out)
	}
	return dst, nil
}

func hostOnlyAdapter() string {
	out, err := virtualbox.RunVBoxQuiet("list", "hostonlyifs")
	if err != nil {
		return "vboxnet0"
	}
	current := ""
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "Name:") {
			current = strings.TrimSpace(strings.TrimPrefix(line, "Name:"))
		} else if strings.HasPrefix(line, "IPAddress:") && strings.Contains(line, config.Global.BaseIPPrefix+".1") {
			return current
		}
	}
	return "vboxnet0"
}

// ─── SSH helpers (NAT port forwarding) ───────────────────────────────────────

func sshConfig() *ssh.ClientConfig {
	cfg, _ := sshutil.BuildSSHConfig()
	return cfg
}

func runSSHPort(port, cmd string) (string, error) {
	client, err := ssh.Dial("tcp", "127.0.0.1:"+port, sshConfig())
	if err != nil {
		return "", err
	}
	defer client.Close()
	session, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer session.Close()
	out, err := session.CombinedOutput(cmd)
	return string(out), err
}

func uploadToPort(port, localPath, remotePath string) error {
	cfg := sshConfig()
	scpClient := scp.NewClient("127.0.0.1:"+port, cfg)
	f, err := os.Open(localPath)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = scpClient.Connect(); err != nil {
		return err
	}
	defer scpClient.Close()
	return scpClient.CopyFromFile(context.Background(), *f, remotePath, "0644")
}

func waitSSH(port string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := runSSHPort(port, "echo ready"); err == nil {
			return nil
		}
		time.Sleep(8 * time.Second)
	}
	return fmt.Errorf("SSH no disponible en puerto %s tras %.0fs — asegúrate de que PasswordAuthentication yes esté en sshd_config de la plantilla", port, timeout.Seconds())
}

// ─── Database configuration ───────────────────────────────────────────────────

func configureMariaDB(port, dbName, dbUser, dbPass string) error {
	sql := fmt.Sprintf(
		"CREATE DATABASE IF NOT EXISTS `%s`;\n"+
			"CREATE USER IF NOT EXISTS '%s'@'%%' IDENTIFIED BY '%s';\n"+
			"GRANT ALL PRIVILEGES ON `%s`.* TO '%s'@'%%';\n"+
			"FLUSH PRIVILEGES;\n",
		dbName, dbUser, dbPass, dbName, dbUser)

	tmp, err := os.CreateTemp("", "mariadb_setup_*.sql")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	tmp.WriteString(sql)
	tmp.Close()

	remote := "/tmp/setup.sql"
	if err := uploadToPort(port, tmp.Name(), remote); err != nil {
		return fmt.Errorf("error subiendo SQL: %v", err)
	}
	out, err := runSSHPort(port, "sudo mysql -u root < "+remote+" && rm -f "+remote)
	if err != nil {
		return fmt.Errorf("error ejecutando SQL: %v (%s)", err, out)
	}
	return nil
}

func configurePostgreSQL(port, dbName, dbUser, dbPass string) error {
	cmds := []string{
		fmt.Sprintf(`sudo -u postgres psql -c "CREATE DATABASE \"%s\";"`, dbName),
		fmt.Sprintf(`sudo -u postgres psql -c "CREATE USER \"%s\" WITH PASSWORD '%s';"`, dbUser, dbPass),
		fmt.Sprintf(`sudo -u postgres psql -c "GRANT ALL PRIVILEGES ON DATABASE \"%s\" TO \"%s\";"`, dbName, dbUser),
		fmt.Sprintf(`sudo -u postgres psql -d "%s" -c "GRANT ALL ON SCHEMA public TO \"%s\";"`, dbName, dbUser),
		// Permisos para tablas existentes
		fmt.Sprintf(`sudo -u postgres psql -d "%s" -c "GRANT ALL ON ALL TABLES IN SCHEMA public TO \"%s\";"`, dbName, dbUser),
		// Permisos para secuencias (sequences) — usadas por SERIAL
		fmt.Sprintf(`sudo -u postgres psql -d "%s" -c "GRANT ALL ON ALL SEQUENCES IN SCHEMA public TO \"%s\";"`, dbName, dbUser),
		// Permisos por defecto para objetos futuros
		fmt.Sprintf(`sudo -u postgres psql -d "%s" -c "ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT ALL ON TABLES TO \"%s\";"`, dbName, dbUser),
		fmt.Sprintf(`sudo -u postgres psql -d "%s" -c "ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT ALL ON SEQUENCES TO \"%s\";"`, dbName, dbUser),
	}
	for _, cmd := range cmds {
		if out, err := runSSHPort(port, cmd); err != nil {
			return fmt.Errorf("error psql: %v (%s)", err, out)
		}
	}
	return nil
}

// ─── HTTP Handlers ─────────────────────────────────────────────────────────────

// HandleProvisionDB handles POST /api/dbaas/provision (multipart form).
// Streams provisioning progress via SSE.
func HandleProvisionDB(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	provisionMu.Lock()
	defer provisionMu.Unlock()

	r.ParseMultipartForm(50 << 20)

	dbName := sanitize(strings.TrimSpace(r.FormValue("dbName")))
	dbUser := sanitize(strings.TrimSpace(r.FormValue("dbUser")))
	engine := strings.ToLower(strings.TrimSpace(r.FormValue("engine")))

	if dbName == "" || dbUser == "" {
		api.JSONError(w, "dbName y dbUser son obligatorios")
		return
	}
	if engine != "mariadb" && engine != "postgresql" {
		api.JSONError(w, "engine debe ser 'mariadb' o 'postgresql'")
		return
	}

	// Save optional .sql file
	var sqlTempPath string
	if sqlFile, sqlHeader, err := r.FormFile("sqlFile"); err == nil {
		defer sqlFile.Close()
		sqlTempPath = "./temp_dbaas_" + sqlHeader.Filename
		tf, err := os.Create(sqlTempPath)
		if err != nil {
			api.JSONError(w, "Error guardando .sql: "+err.Error())
			return
		}
		io.Copy(tf, sqlFile)
		tf.Close()
		defer os.Remove(sqlTempPath)
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		api.JSONError(w, "streaming no soportado")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	send := func(pct int, msg string) {
		escaped := strings.ReplaceAll(strings.ReplaceAll(msg, `\`, `\\`), `"`, `'`)
		fmt.Fprintf(w, "data: {\"progress\":%d,\"message\":\"%s\"}\n\n", pct, escaped)
		flusher.Flush()
		logActivity("[%s/%s] %d%% — %s", dbName, engine, pct, msg)
	}

	dbPass := generatePassword(16)
	dbPort := "3306"
	if engine == "postgresql" {
		dbPort = "5432"
	}

	send(5, "Validando parámetros...")

	newIP, err := nextFreeIP()
	if err != nil {
		send(-1, "Error asignando IP: "+err.Error())
		return
	}
	send(10, "IP asignada: "+newIP)

	diskUUID, err := templateDiskUUID(engine)
	if err != nil {
		send(-1, "Error localizando plantilla "+engine+": "+err.Error())
		return
	}
	send(15, "Disco plantilla localizado")

	// SSH NAT port in range 4300+ to avoid collisions
	ipParts := strings.Split(newIP, ".")
	ipOffset := 0
	fmt.Sscanf(ipParts[3], "%d", &ipOffset)
	sshPort := fmt.Sprintf("%d", 4300+ipOffset)

	vmName := fmt.Sprintf("db-%s-%s", dbName, engine[:4])

	send(20, "Creando VM '"+vmName+"'...")
	logActivity("Aprovisionando: DB='%s' motor=%s IP=%s VM=%s", dbName, engine, newIP, vmName)

	if _, err := virtualbox.RunVBox("createvm", "--name", vmName, "--ostype", "Debian_64", "--register"); err != nil {
		send(-1, "Error creando VM: "+err.Error())
		return
	}

	virtualbox.RunVBox("modifyvm", vmName,
		"--memory", "512", "--ioapic", "on",
		"--nic1", "nat",
		"--natpf1", fmt.Sprintf("ssh,tcp,127.0.0.1,%s,,22", sshPort),
		"--nic2", "hostonly", "--hostonlyadapter2", hostOnlyAdapter(),
	)
	virtualbox.RunVBox("storagectl", vmName, "--name", "SATA", "--add", "sata")

	templateVM := templateMariaDB
	if engine == "postgresql" {
		templateVM = templatePostgreSQL
	}

	send(28, "Apagando plantilla brevemente para clonar disco (~30s)...")
	clonedDisk, err := cloneDisk(templateVM, diskUUID, vmName)
	if err != nil {
		virtualbox.RunVBoxQuiet("unregistervm", vmName, "--delete")
		send(-1, "Error clonando disco: "+err.Error())
		return
	}
	send(33, "Disco clonado — plantilla reiniciada. Adjuntando a VM...")

	if _, err := virtualbox.RunVBox("storageattach", vmName,
		"--storagectl", "SATA", "--port", "0", "--device", "0",
		"--type", "hdd", "--medium", clonedDisk); err != nil {
		virtualbox.RunVBoxQuiet("unregistervm", vmName, "--delete")
		os.Remove(clonedDisk)
		send(-1, "Error adjuntando disco: "+err.Error())
		return
	}

	send(36, "Iniciando VM en modo headless...")
	virtualbox.RunVBox("startvm", vmName, "--type", "headless")

	send(40, "Esperando arranque del sistema...")
	for i := 1; i <= 6; i++ {
		time.Sleep(5 * time.Second)
		send(40+(i*2), fmt.Sprintf("Arrancando... %ds", i*5))
	}

	send(55, "Verificando disponibilidad SSH (hasta 3 min)...")
	if err := waitSSH(sshPort, 3*time.Minute); err != nil {
		virtualbox.RunVBoxQuiet("controlvm", vmName, "poweroff")
		time.Sleep(3 * time.Second)
		virtualbox.RunVBoxQuiet("unregistervm", vmName, "--delete-all")
		send(-1, err.Error())
		return
	}
	send(68, "SSH disponible — configurando red...")

	ifaceContent := fmt.Sprintf(
		"auto eth1\\niface eth1 inet static\\n  address %s\\n  netmask 255.255.255.0\\n", newIP)
	runSSHPort(sshPort, fmt.Sprintf(
		`sudo bash -c "printf '%s' > /etc/network/interfaces.d/eth1-static"`, ifaceContent))
	runSSHPort(sshPort, fmt.Sprintf(
		"sudo ip addr add %s/24 dev eth1 2>/dev/null || true; sudo ip link set eth1 up", newIP))
	time.Sleep(time.Second)

	send(72, "Red configurada — creando base de datos...")
	send(78, fmt.Sprintf("Creando BD '%s' y usuario '%s'...", dbName, dbUser))

	var dbErr error
	if engine == "mariadb" {
		dbErr = configureMariaDB(sshPort, dbName, dbUser, dbPass)
	} else {
		dbErr = configurePostgreSQL(sshPort, dbName, dbUser, dbPass)
	}
	if dbErr != nil {
		send(-1, "Error configurando BD: "+dbErr.Error())
		return
	}
	logActivity("BD '%s' creada en '%s' (%s)", dbName, vmName, engine)

	if sqlTempPath != "" {
		send(88, "Subiendo y ejecutando archivo .sql...")
		remotePath := fmt.Sprintf("/home/%s/init.sql", config.Global.SSHUser)
		if err := uploadToPort(sshPort, sqlTempPath, remotePath); err != nil {
			send(-1, "Error subiendo .sql: "+err.Error())
			return
		}
		var execCmd string
		if engine == "mariadb" {
			execCmd = fmt.Sprintf("sudo mysql -u root '%s' < '%s'", dbName, remotePath)
		} else {
			execCmd = fmt.Sprintf("sudo -u postgres psql -d '%s' -f '%s'", dbName, remotePath)
		}
		if out, err := runSSHPort(sshPort, execCmd); err != nil {
			send(-1, fmt.Sprintf("Error ejecutando .sql: %v — %s", err, out))
			return
		}
		runSSHPort(sshPort, "rm -f "+remotePath)
		logActivity("Archivo .sql ejecutado en '%s'", dbName)
	}

	send(96, "Guardando metadatos...")
	inst := DBInstance{
		Name:      dbName,
		DBName:    dbName,
		DBUser:    dbUser,
		DBPass:    dbPass,
		Engine:    engine,
		IP:        newIP,
		Port:      dbPort,
		VMName:    vmName,
		CreatedAt: time.Now().Format(time.RFC3339),
	}
	insts := loadInstances()
	insts = append(insts, inst)
	saveInstances(insts)
	logActivity("Instancia '%s' (%s) lista. IP=%s Puerto=%s", dbName, engine, newIP, dbPort)

	finalJSON := fmt.Sprintf(
		`{"progress":100,"message":"Base de datos lista","done":true,"name":"%s","engine":"%s","ip":"%s","port":"%s","dbName":"%s","dbUser":"%s","dbPass":"%s"}`,
		dbName, engine, newIP, dbPort, dbName, dbUser, dbPass)
	fmt.Fprintf(w, "data: %s\n\n", finalJSON)
	flusher.Flush()
}

// HandleListDBInstances handles GET /api/dbaas/instances.
// Returns instances enriched with live VM state.
func HandleListDBInstances(w http.ResponseWriter, r *http.Request) {
	insts := loadInstances()

	type enriched struct {
		DBInstance
		State string `json:"state"`
	}

	result := make([]enriched, len(insts))
	for i, inst := range insts {
		result[i] = enriched{inst, virtualbox.GetVMState(inst.VMName)}
	}
	api.JSONOK(w, result)
}

// HandleInstanceAction handles all instance lifecycle actions:
//
//	DELETE /api/dbaas/instances/{name}       → delete
//	POST   /api/dbaas/instances/{name}/stop  → power off VM
//	POST   /api/dbaas/instances/{name}/start → start VM headless
func HandleInstanceAction(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/dbaas/instances/")
	parts := strings.SplitN(path, "/", 2)
	name := parts[0]
	action := ""
	if len(parts) > 1 {
		action = parts[1]
	}

	insts := loadInstances()
	var target *DBInstance
	for i := range insts {
		if insts[i].Name == name {
			target = &insts[i]
			break
		}
	}
	if target == nil {
		api.JSONError(w, "Instancia '"+name+"' no encontrada")
		return
	}

	switch {
	case r.Method == "DELETE" && action == "":
		logActivity("Eliminando instancia '%s' (VM: %s)...", name, target.VMName)
		virtualbox.RunVBoxQuiet("controlvm", target.VMName, "poweroff")
		time.Sleep(3 * time.Second)
		virtualbox.RunVBoxQuiet("unregistervm", target.VMName, "--delete-all")

		newInsts := make([]DBInstance, 0, len(insts)-1)
		for _, inst := range insts {
			if inst.Name != name {
				newInsts = append(newInsts, inst)
			}
		}
		saveInstances(newInsts)
		logActivity("Instancia '%s' eliminada", name)
		api.JSONOK(w, api.Response{Success: true, Message: "Instancia '" + name + "' eliminada"})

	case r.Method == "POST" && action == "stop":
		logActivity("Apagando instancia '%s' (VM: %s)...", name, target.VMName)
		if _, err := virtualbox.RunVBox("controlvm", target.VMName, "poweroff"); err != nil {
			api.JSONError(w, "Error apagando VM: "+err.Error())
			return
		}
		logActivity("Instancia '%s' apagada", name)
		api.JSONOK(w, api.Response{Success: true, Message: "VM apagada"})

	case r.Method == "POST" && action == "start":
		logActivity("Encendiendo instancia '%s' (VM: %s)...", name, target.VMName)
		if _, err := virtualbox.RunVBox("startvm", target.VMName, "--type", "headless"); err != nil {
			api.JSONError(w, "Error iniciando VM: "+err.Error())
			return
		}
		logActivity("Instancia '%s' encendida", name)
		api.JSONOK(w, api.Response{Success: true, Message: "VM iniciada"})

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// HandleDBActivityLog handles GET /api/dbaas/activity.
func HandleDBActivityLog(w http.ResponseWriter, r *http.Request) {
	activityLogMu.Lock()
	logs := make([]string, len(activityLog))
	copy(logs, activityLog)
	activityLogMu.Unlock()
	api.JSONOK(w, logs)
}
