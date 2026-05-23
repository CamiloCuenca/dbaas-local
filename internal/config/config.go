package config

import "os"

type Config struct {
	SSHUser      string
	BaseIPPrefix string
	VBoxHostIP   string
	VBoxHostUser string
}

var Global Config

func Load() {
	Global = Config{
		SSHUser:      getEnv("SSH_USER", "vagrant"),
		BaseIPPrefix: getEnv("BASE_IP_PREFIX", "192.168.10"),
		VBoxHostIP:   getEnv("VBOX_HOST_IP", ""),
		VBoxHostUser: getEnv("VBOX_HOST_USER", "vagrant"),
	}
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
