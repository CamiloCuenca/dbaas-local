package sshutil

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"dbaas-local/internal/config"
	scp "github.com/bramvdbogaerde/go-scp"
	"golang.org/x/crypto/ssh"
)

func sshKeyPath() string {
	if v := os.Getenv("SSH_KEY_PATH"); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".vagrant.d", "insecure_private_key")
}

func BuildSSHConfig() (*ssh.ClientConfig, error) {
	methods := []ssh.AuthMethod{ssh.Password(config.Global.SSHUser)}
	if key, err := os.ReadFile(sshKeyPath()); err == nil {
		if signer, err := ssh.ParsePrivateKey(key); err == nil {
			methods = append([]ssh.AuthMethod{ssh.PublicKeys(signer)}, methods...)
		}
	}
	return &ssh.ClientConfig{
		User:            config.Global.SSHUser,
		Auth:            methods,
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         10 * time.Second,
	}, nil
}

func RunSSH(ip, command string) (string, error) {
	cfg, _ := BuildSSHConfig()
	client, err := ssh.Dial("tcp", ip+":22", cfg)
	if err != nil {
		return "", err
	}
	defer client.Close()
	session, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer session.Close()
	out, err := session.CombinedOutput(command)
	return string(out), err
}

func UploadFile(ip, localPath, remotePath string) error {
	cfg, _ := BuildSSHConfig()
	scpClient := scp.NewClient(ip+":22", cfg)
	f, err := os.Open(localPath)
	if err != nil {
		return fmt.Errorf("error abriendo archivo: %v", err)
	}
	defer f.Close()
	if err = scpClient.Connect(); err != nil {
		return fmt.Errorf("error conectando SCP: %v", err)
	}
	defer scpClient.Close()
	return scpClient.CopyFromFile(context.Background(), *f, remotePath, "0644")
}

func CreateRemoteFile(ip, remotePath, content string) error {
	tmp, err := os.CreateTemp("", "remote-*.txt")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	tmp.WriteString(content)
	tmp.Close()
	remoteTmp := "/tmp/dbaas-remote-temp.txt"
	if err := UploadFile(ip, tmp.Name(), remoteTmp); err != nil {
		return err
	}
	_, err = RunSSH(ip, fmt.Sprintf("sudo mv %s %s && sudo chmod 644 %s", remoteTmp, remotePath, remotePath))
	return err
}
