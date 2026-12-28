#!/usr/bin/env python
import os
import sys


def main():
    os.environ.setdefault('DJANGO_SETTINGS_MODULE', 'config.settings')
    if sys.argv[1:2] == ["test"] and any(
        arg.split("=")[0] == "--parallel" for arg in sys.argv
    ):
        import multiprocessing

        # Django 5.2 умеет создавать тестовые БД для spawn и fork, но не
        # для forkserver, который Python 3.14 выбирает в Linux по умолчанию.
        if (
            multiprocessing.get_start_method(allow_none=True) is None
            and multiprocessing.get_all_start_methods()[0] == "forkserver"
        ):
            multiprocessing.set_start_method("spawn")

    from django.core.management import execute_from_command_line

    execute_from_command_line(sys.argv)


if __name__ == '__main__':
    main()
