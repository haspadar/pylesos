package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

func main() {
	if len(os.Args) != 3 || os.Args[1] != "fetch" {
		fmt.Fprintln(os.Stderr, "Использование: pylesos fetch <url>")
		os.Exit(1)
	}

	client := http.Client{Timeout: 10 * time.Second}
	response, err := client.Get(os.Args[2])
	if err != nil {
		fmt.Fprintln(os.Stderr, "Ошибка запроса:", err)
		os.Exit(1)
	}

	_, copyErr := io.Copy(os.Stdout, response.Body)
	closeErr := response.Body.Close()
	if copyErr != nil {
		fmt.Fprintln(os.Stderr, "Ошибка вывода тела:", copyErr)
	}
	if closeErr != nil {
		fmt.Fprintln(os.Stderr, "Ошибка закрытия тела:", closeErr)
	}
	if copyErr != nil || closeErr != nil {
		os.Exit(1)
	}
}
