# aws-ui

Lokalny interfejs webowy do AWS w jednym pliku binarnym (Windows, macOS):

- instancje zarządzane przez SSM,
- tunele SSM (port forwarding), także do hostów za instancją, np. RDS,
- podgląd CodePipeline (tylko odczyt).

## Uruchomienie

```
go run .
```

Program otwiera przeglądarkę pod adresem z jednorazowo wygenerowanym tokenem. Flagi: `-port 8765`, `-no-open`.

Budowanie: `go build -o aws-ui.exe .` (Windows) lub `go build -o aws-ui .` (macOS).

## Wymagania

- profile w `~/.aws/config`,
- AWS CLI v2 do logowania i tuneli,
- [Session Manager plugin](https://docs.aws.amazon.com/systems-manager/latest/userguide/session-manager-working-with-install-plugin.html) do tuneli.

Uprawnienia IAM: `ssm:DescribeInstanceInformation`, `ssm:StartSession`, `ssm:TerminateSession`, `ec2:DescribeInstances` (nazwy), `codepipeline:ListPipelines`, `codepipeline:ListPipelineExecutions`, `codepipeline:GetPipelineState`.

Profile z MFA wpisywanym ręcznie (`mfa_serial`) nie są obsługiwane.

## Bezpieczeństwo

Serwer nasłuchuje tylko na `127.0.0.1`, wymaga tokenu ze startu i sprawdza nagłówki `Host` oraz `Origin`. Nie ma endpointu wykonującego dowolne komendy. Zamknięcie programu przez Ctrl+C kończy tunele.
