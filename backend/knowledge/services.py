import uuid

from django.core.exceptions import ValidationError
from django.db import transaction

from .book_files import inspect_book_file
from .covers import read_cover_image, read_image
from .models import Book, KnowledgeProfile, UserLibraryBook
from .publication_rights import confirmed_publication_rights
from .storage import (
    book_cover_storage_key,
    book_storage_key,
    profile_avatar_storage_key,
    storage_uploads,
)
from .storage_cleanup import (
    BOOK_COVER_REPLACED,
    PROFILE_AVATAR_DELETED,
    PROFILE_AVATAR_REPLACED,
    enqueue_storage_cleanup,
)


def add_to_library(user, book):
    return UserLibraryBook.objects.get_or_create(user=user, book=book)


def save_reading_progress(*, user, book, reading_location, reading_percentage):
    # При первом сохранении создаём запись сразу с прогрессом, без промежуточного нуля.
    entry, _ = UserLibraryBook.objects.update_or_create(
        user=user,
        book=book,
        defaults={
            "reading_location": reading_location,
            "reading_percentage": reading_percentage,
        },
    )
    return entry


def create_book(
    *,
    user,
    content,
    title,
    author,
    description,
    format,
    visibility,
    language="",
    year=None,
    publisher="",
    cover=None,
    publication_basis=None,
    rights_confirmation=False,
    storage=None,
):
    if format not in Book.Format.values:
        raise ValidationError({"format": "Неподдерживаемый формат книги."})

    rights = confirmed_publication_rights(
        visibility=visibility,
        publication_basis=publication_basis,
        confirmation=rights_confirmation,
    )
    preview = inspect_book_file(content, format)

    book_id = uuid.uuid4()
    storage_key = book_storage_key(book_id, format)
    cover_content = None
    cover_media_type = None
    if cover is not None:
        cover_content, cover_media_type = read_cover_image(
            cover,
            getattr(cover, "content_type", None),
        )
    elif preview and preview.cover:
        cover_content = preview.cover
        cover_media_type = preview.cover_media_type

    cover_key = (
        book_cover_storage_key(book_id, cover_media_type)
        if cover_content and cover_media_type
        else ""
    )
    book = Book(
        id=book_id,
        title=title,
        author=author,
        description=description,
        language=language,
        year=year,
        publisher=publisher,
        format=format,
        uploaded_by=user,
        visibility=visibility,
        status=Book.Status.PROCESSING,
        storage_key=storage_key,
        cover_key=cover_key,
        **rights,
    )
    # Внешний блок удалит файлы и при ошибке фиксации транзакции.
    with storage_uploads(storage) as upload, transaction.atomic():
        book.full_clean()
        book.save(force_insert=True)
        upload(storage_key, content)
        if cover_key:
            upload(cover_key, cover_content)

        book.status = Book.Status.READY
        book.save(update_fields=("status", "updated_at"))
        UserLibraryBook.objects.create(user=user, book=book)

    return book


def _save_changes(instance, changes, file_field, reason, *, extra_fields=()):
    if not changes and not extra_fields:
        return instance

    previous = {field: getattr(instance, field) for field in changes}
    try:
        with transaction.atomic():
            for field, value in changes.items():
                setattr(instance, field, value)
            instance.full_clean()
            instance.save(update_fields=(*changes, *extra_fields))
            if previous.get(file_field):
                enqueue_storage_cleanup(previous[file_field], reason)
    except Exception:
        # Откат транзакции не восстанавливает поля Python-объекта.
        for field, value in previous.items():
            setattr(instance, field, value)
        raise
    return instance


def update_book_metadata(*, book, data, storage=None):
    changes = dict(data)
    cover = changes.pop("cover", None)
    with storage_uploads(storage) as upload:
        if cover is not None:
            content, media_type = read_cover_image(
                cover, getattr(cover, "content_type", None)
            )
            changes["cover_key"] = book_cover_storage_key(book.id, media_type)
            upload(changes["cover_key"], content)
        return _save_changes(
            book,
            changes,
            "cover_key",
            BOOK_COVER_REPLACED,
            extra_fields=("updated_at",),
        )


def _upload_avatar(profile, avatar, upload):
    content, media_type = read_image(
        avatar, getattr(avatar, "content_type", None), subject="Аватар"
    )
    key = profile_avatar_storage_key(profile.public_id, media_type)
    upload(key, content)
    return key


def create_knowledge_profile(*, user, data, storage=None):
    values = dict(data)
    avatar = values.pop("avatar", None)
    profile = KnowledgeProfile(user=user, **values)
    with storage_uploads(storage) as upload:
        if avatar is not None:
            profile.avatar = _upload_avatar(profile, avatar, upload)
        with transaction.atomic():
            profile.full_clean()
            profile.save(force_insert=True)
    return profile


def update_knowledge_profile(*, profile, data, storage=None):
    changes = dict(data)
    avatar = changes.pop("avatar", None)
    with storage_uploads(storage) as upload:
        if avatar is not None:
            changes["avatar"] = _upload_avatar(profile, avatar, upload)
        return _save_changes(profile, changes, "avatar", PROFILE_AVATAR_REPLACED)


def delete_knowledge_profile_avatar(*, profile):
    if not profile.avatar:
        return profile

    old_avatar_key = profile.avatar
    with transaction.atomic():
        profile.avatar = ""
        profile.save(update_fields=("avatar",))
        enqueue_storage_cleanup(old_avatar_key, PROFILE_AVATAR_DELETED)

    return profile
