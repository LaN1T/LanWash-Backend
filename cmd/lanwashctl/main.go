// Команда lanwashctl — служебные действия на сервере.
//
//	lanwashctl migrate
//	lanwashctl create-admin --name "Имя" --phone +79990000000   (пароль читается из stdin)
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/mixelka75/lanwash-backend/internal/app"
	"github.com/mixelka75/lanwash-backend/internal/auth"
	"github.com/mixelka75/lanwash-backend/internal/db"
	"github.com/mixelka75/lanwash-backend/internal/payments"
)

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "lanwashctl:", err)
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("команды: migrate, create-admin")
	}
	ctx := context.Background()
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return fmt.Errorf("DATABASE_URL не задан")
	}
	pool, err := db.Open(ctx, url)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	switch args[0] {
	case "migrate":
		fmt.Fprintln(stdout, "миграции применены")
		return nil
	case "create-admin":
		fs := flag.NewFlagSet("create-admin", flag.ContinueOnError)
		name := fs.String("name", "", "имя администратора")
		phone := fs.String("phone", "", "телефон для входа в LanWash Бизнес")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		fmt.Fprint(stdout, "Пароль (8+ символов, буквы разного регистра и цифры): ")
		line, err := bufio.NewReader(stdin).ReadString('\n')
		if err != nil && err != io.EOF {
			return err
		}
		box, err := auth.NewBox(os.Getenv("APP_SECRET"))
		if err != nil {
			return err
		}
		svc := app.New(pool, box, nil, payments.Disabled{}, app.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		user, err := svc.CreateAdmin(ctx, *name, *phone, strings.TrimRight(line, "\r\n"))
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "\nадминистратор создан: %s (%s)\n", user.Name, user.Phone)
		return nil
	}
	return fmt.Errorf("неизвестная команда %q", args[0])
}
