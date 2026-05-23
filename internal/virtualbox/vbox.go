package virtualbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"dbaas-local/internal/config"
	"golang.org/x/crypto/ssh"
)

var vboxManage = vboxManagePath()

func vboxManagePath() string {
	if v := os.Getenv("VBOX_MANAGE"); v != "" {
		return v
	}
	if runtime.GOOS == "windows" {
		return `C:\Program Files\Oracle\VirtualBox\VBoxManage.exe`
	}
	return "VBoxManage"
}

func sshKeyPath() string {
	if v := os.Getenv("SSH_KEY_PATH"); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".vagrant.d", "insecure_private_key")
}

func remoteRun(args []string) (string, error) {
	cmd := fmt.Sprintf("%s %s", vboxManage, strings.Join(args, " "))
	key, err := os.ReadFile(sshKeyPath())
	if err != nil {
		return "", fmt.Errorf("llave SSH no encontrada: %v", err)
	}
	signer, _ := ssh.ParsePrivateKey(key)
	cfg := &ssh.ClientConfig{
		User:            config.Global.VBoxHostUser,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer), ssh.Password(config.Global.VBoxHostUser)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         10 * time.Second,
	}
	client, err := ssh.Dial("tcp", config.Global.VBoxHostIP+":22", cfg)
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

func RunVBox(args ...string) (string, error) {
	fmt.Printf("[VBox] %s\n", strings.Join(args, " "))
	if config.Global.VBoxHostIP != "" {
		return remoteRun(args)
	}
	out, err := exec.Command(vboxManage, args...).CombinedOutput()
	if err != nil {
		fmt.Printf("[VBox Error] %v | %s\n", err, string(out))
	}
	return string(out), err
}

func RunVBoxQuiet(args ...string) (string, error) {
	if config.Global.VBoxHostIP != "" {
		return remoteRun(args)
	}
	out, err := exec.Command(vboxManage, args...).CombinedOutput()
	return string(out), err
}

func GetVMState(vmName string) string {
	out, err := RunVBoxQuiet("showvminfo", vmName, "--machinereadable")
	if err != nil {
		return "unknown"
	}
	for _, line := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, "VMState=") {
			return strings.Trim(strings.TrimPrefix(line, "VMState="), "\"\r\n ")
		}
	}
	return "unknown"
}
