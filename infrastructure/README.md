# Инфраструктура

Из корня проекта

- Запуск — `docker compose up`
- Проверка — `./infrastructure/scripts/check-env local`

Production — [OpenPage-N-deploy](https://github.com/openpage-dot-rf/OpenPage-N-deploy).


- Для управления локальным кластером через klocal ...  — `alias klocal='docker exec openpage-n-k3s-1 kubectl'`