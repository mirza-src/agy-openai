"""Antigravity (CLI) model-provider plugin backed by the local agy-openai server."""

from __future__ import annotations

import json
import os
import tempfile
import urllib.error
import urllib.request
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Iterable, Optional

from providers import register_provider
from providers.base import ProviderProfile

DEFAULT_BASE_URL = "http://127.0.0.1:8089/v1"
SUPPORTED_REASONING_EFFORTS = ("low", "medium", "high", "xhigh", "max")
FALLBACK_MODELS = (
    "gemini-4-neon",
    "gemini-4-carbon",
    "gemini-helium",
    "gemini-4-hydrogen",
    "claude-opus-5-5",
    "claude-sonnet-5-5",
)


def _resolve_base_url(base_url: Optional[str] = None) -> str:
    raw = (base_url or os.environ.get("AGY_OPENAI_URL") or DEFAULT_BASE_URL).strip()
    return raw.rstrip("/")


def _resolve_api_key(api_key: Optional[str] = None) -> str:
    return (api_key or os.environ.get("AGY_OPENAI_API_KEY") or "local").strip()


def _http_get_json(url: str, api_key: str, timeout: float = 10.0) -> dict[str, Any]:
    req = urllib.request.Request(url, method="GET")
    if api_key and api_key != "local":
        req.add_header("Authorization", f"Bearer {api_key}")
    with urllib.request.urlopen(req, timeout=timeout) as resp:
        return json.loads(resp.read().decode("utf-8"))


def _parse_reset_at(value: Any) -> Optional[datetime]:
    if not isinstance(value, str) or not value.strip():
        return None
    try:
        dt = datetime.fromisoformat(value.strip().replace("Z", "+00:00"))
    except ValueError:
        return None
    return dt if dt.tzinfo else dt.replace(tzinfo=timezone.utc)


def _dedupe_models(items: Iterable[Any]) -> list[str]:
    models: list[str] = []
    seen: set[str] = set()
    for item in items:
        mid = str(item or "").strip()
        if mid and mid not in seen:
            seen.add(mid)
            models.append(mid)
    return models


def _models_cache_path() -> Path:
    try:
        from hermes_constants import get_hermes_home

        home = Path(get_hermes_home())
    except Exception:
        raw = os.environ.get("HERMES_HOME", "").strip()
        home = Path(os.path.expanduser(os.path.expandvars(raw))) if raw else Path.home() / ".hermes"
    return home / "cache" / "agy_openai_models.json"


def _load_cached_models() -> list[str] | None:
    path = _models_cache_path()
    try:
        payload = json.loads(path.read_text(encoding="utf-8"))
    except Exception:
        return None
    raw_models = payload.get("models") if isinstance(payload, dict) else payload
    if not isinstance(raw_models, list):
        return None
    models = _dedupe_models(item for item in raw_models if isinstance(item, str))
    return models or None


def _save_cached_models(models: list[str]) -> None:
    if not models:
        return
    path = _models_cache_path()
    tmp_path: Optional[Path] = None
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
        payload = {
            "models": list(models),
            "updated_at": datetime.now(timezone.utc).isoformat(),
        }
        fd, tmp_name = tempfile.mkstemp(prefix=f".{path.name}.", dir=str(path.parent))
        tmp_path = Path(tmp_name)
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            json.dump(payload, fh)
        os.replace(tmp_path, path)
    except Exception:
        if tmp_path is not None:
            try:
                tmp_path.unlink(missing_ok=True)
            except Exception:
                pass


def _fallback_catalog() -> list[str]:
    try:
        from hermes_cli.models_catalog_static import CuratedFallbackModels

        return CuratedFallbackModels(FALLBACK_MODELS)
    except Exception:
        return list(FALLBACK_MODELS)


def _fetch_models(base_url: Optional[str] = None, api_key: Optional[str] = None, timeout: float = 8.0) -> list[str] | None:
    url = f"{_resolve_base_url(base_url)}/models"
    try:
        payload = _http_get_json(url, _resolve_api_key(api_key), timeout=timeout)
    except Exception:
        return None
    rows = payload.get("data")
    if not isinstance(rows, list):
        return None
    models = _dedupe_models(row.get("id") for row in rows if isinstance(row, dict))
    return models or None


def _picker_catalog(force_refresh: bool = False) -> list[str]:
    del force_refresh
    live = _fetch_models()
    if live:
        _save_cached_models(live)
        return live
    cached = _load_cached_models()
    if cached:
        return cached
    return _fallback_catalog()


def _short_label(group: str, label: str) -> str:
    clean_label = label.replace(" Limit Remaining", "").strip()
    if group and clean_label:
        return f"{group} ({clean_label})"
    return group or clean_label or "Quota"


class AgyOpenAIProfile(ProviderProfile):
    """First-class Hermes provider backed by the local agy-openai HTTP server."""

    def resolve_api_key_secret(self) -> tuple[str, str] | None:
        return ("agy-openai", _resolve_api_key())

    def create_client(self, **client_kwargs: Any) -> Any:
        import openai

        base_url = _resolve_base_url(client_kwargs.get("base_url"))
        api_key = _resolve_api_key(client_kwargs.get("api_key"))
        timeout = float(client_kwargs.get("timeout") or 600.0)
        headers: dict[str, str] = {}
        extra_headers = client_kwargs.get("default_headers")
        if isinstance(extra_headers, dict):
            headers.update({str(k): str(v) for k, v in extra_headers.items()})
        session_id = str(client_kwargs.get("session_id") or "").strip()
        if session_id:
            headers.setdefault("X-Session-ID", session_id)
        return openai.OpenAI(
            base_url=base_url,
            api_key=api_key,
            timeout=timeout,
            default_headers=headers or None,
        )

    def supported_reasoning_efforts(self, model: str | None) -> tuple[str, ...] | None:
        del model
        return SUPPORTED_REASONING_EFFORTS

    def build_api_kwargs_extras(
        self,
        *,
        reasoning_config: dict | None = None,
        **context: Any,
    ) -> tuple[dict[str, Any], dict[str, Any]]:
        del context
        if not isinstance(reasoning_config, dict):
            return {}, {}
        if reasoning_config.get("enabled") is False:
            return {}, {"reasoning_effort": "none"}
        effort = str(reasoning_config.get("effort") or "").strip().lower()
        if not effort:
            return {}, {}
        return {}, {"reasoning_effort": effort}

    def fetch_models(
        self,
        *,
        api_key: str | None = None,
        base_url: str | None = None,
        timeout: float = 8.0,
    ) -> list[str] | None:
        return _fetch_models(base_url=base_url, api_key=api_key, timeout=timeout)

    def fetch_account_usage(
        self,
        *,
        base_url: str | None = None,
        api_key: str | None = None,
    ) -> Any:
        from agent.account_usage import AccountUsageSnapshot, AccountUsageWindow

        now = datetime.now(timezone.utc)
        url = f"{_resolve_base_url(base_url)}/usage"
        try:
            payload = _http_get_json(url, _resolve_api_key(api_key), timeout=10.0)
        except urllib.error.HTTPError as exc:
            return AccountUsageSnapshot(
                provider=self.name,
                source="agy_openai",
                fetched_at=now,
                title="Antigravity quota",
                unavailable_reason=f"agy-openai /v1/usage returned HTTP {exc.code}",
            )
        except Exception as exc:
            return AccountUsageSnapshot(
                provider=self.name,
                source="agy_openai",
                fetched_at=now,
                title="Antigravity quota",
                unavailable_reason=f"Could not reach agy-openai /v1/usage: {exc}",
            )

        raw_windows = payload.get("windows")
        windows: list[AccountUsageWindow] = []
        has_scope = "scope" in getattr(AccountUsageWindow, "__dataclass_fields__", {})
        if isinstance(raw_windows, list):
            for row in raw_windows:
                if not isinstance(row, dict):
                    continue
                rem = row.get("remaining_percent")
                if not isinstance(rem, (int, float)):
                    continue
                used = max(0.0, min(100.0, 100.0 - float(rem)))
                fields: dict[str, Any] = {
                    "label": _short_label(str(row.get("group") or ""), str(row.get("label") or "")),
                    "used_percent": used,
                    "reset_at": _parse_reset_at(row.get("reset_at")),
                }
                if has_scope:
                    fields["scope"] = "model"
                windows.append(AccountUsageWindow(**fields))

        if not windows:
            raw_text = str(payload.get("raw") or "").strip()
            details = (raw_text,) if raw_text else ()
            return AccountUsageSnapshot(
                provider=self.name,
                source="agy_openai",
                fetched_at=now,
                title="Antigravity quota",
                details=details,
                unavailable_reason=None if details else "No quota windows returned by agy-openai",
            )

        return AccountUsageSnapshot(
            provider=self.name,
            source="agy_openai",
            fetched_at=now,
            title="Antigravity quota",
            windows=tuple(windows),
        )


register_provider(
    AgyOpenAIProfile(
        name="agy_openai",
        aliases=("agy-openai", "antigravity"),
        display_name="Antigravity (CLI)",
        description="Local agy-openai server backed by the official Antigravity CLI (agy)",
        api_mode="chat_completions",
        auth_type="api_key",
        env_vars=("HOME",),
        supports_streaming=True,
        supports_health_check=True,
        supports_model_listing=True,
        ambient_credentials=True,
        base_url=DEFAULT_BASE_URL,
        default_aux_model="",
        static_models=(),
        fallback_models=FALLBACK_MODELS,
        setup_reasoning_efforts=lambda _model: SUPPORTED_REASONING_EFFORTS,
        picker_catalog=_picker_catalog,
    )
)
