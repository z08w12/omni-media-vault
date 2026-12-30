#!/usr/bin/env python3
"""
Telegram MTProto Downloader and Client Helper
Uses Telethon to interact with Telegram's MTProto User API.
Supports testing connection, logging in / generating session,
and downloading media files from channels/messages with progress reporting.
"""

import argparse
import asyncio
import json
import mimetypes
import os
import re
import sys
import time

try:
    from telethon import TelegramClient, errors, functions, types, utils
    from telethon.sessions import StringSession
except ImportError:
    print(json.dumps({
        "ok": False,
        "type": "error",
        "message": "Telethon 未安装，请在 Python 环境中执行 pip install telethon"
    }), flush=True)
    sys.exit(1)


def parse_args():
    parser = argparse.ArgumentParser(description="Telegram MTProto CLI Helper")
    subparsers = parser.add_subparsers(dest="command", required=True)

    # Subcommand: test
    test_p = subparsers.add_parser("test", help="Test MTProto User Client credentials")
    test_p.add_argument("--api-id", required=True, help="Telegram API ID")
    test_p.add_argument("--api-hash", required=True, help="Telegram API Hash")
    test_p.add_argument("--session", required=True, help="StringSession string")

    # Subcommand: send-code
    send_p = subparsers.add_parser("send-code", help="Send authentication code to phone")
    send_p.add_argument("--api-id", required=True, help="Telegram API ID")
    send_p.add_argument("--api-hash", required=True, help="Telegram API Hash")
    send_p.add_argument("--phone", required=True, help="Phone number with country code")

    # Subcommand: sign-in
    sign_p = subparsers.add_parser("sign-in", help="Sign in with code and optional 2FA password")
    sign_p.add_argument("--api-id", required=True, help="Telegram API ID")
    sign_p.add_argument("--api-hash", required=True, help="Telegram API Hash")
    sign_p.add_argument("--phone", required=True, help="Phone number")
    sign_p.add_argument("--code", required=True, help="Verification code")
    sign_p.add_argument("--phone-code-hash", required=True, help="Phone code hash from send-code")
    sign_p.add_argument("--session", required=True, help="Session string from send-code")
    sign_p.add_argument("--password", default=None, help="2FA cloud password if enabled")

    # Subcommand: download
    dl_p = subparsers.add_parser("download", help="Download media from a channel message")
    dl_p.add_argument("--api-id", required=True, help="Telegram API ID")
    dl_p.add_argument("--api-hash", required=True, help="Telegram API Hash")
    dl_p.add_argument("--session", required=True, help="StringSession string")
    dl_p.add_argument("--channel", required=True, help="Channel username or -100 ID")
    dl_p.add_argument("--msg-id", type=int, required=True, help="Message ID")
    dl_p.add_argument("--out-dir", required=True, help="Destination directory for download")
    dl_p.add_argument("--max-size", type=int, default=0, help="Maximum allowed file size in bytes")

    # Subcommand: search
    sr_p = subparsers.add_parser("search", help="Search media across joined channels and groups")
    sr_p.add_argument("--api-id", required=True, help="Telegram API ID")
    sr_p.add_argument("--api-hash", required=True, help="Telegram API Hash")
    sr_p.add_argument("--session", required=True, help="StringSession string")
    sr_p.add_argument("--query", required=True, help="Search query")
    sr_p.add_argument("--mode", choices=["default", "video", "all"], default="default", help="Search filter mode")
    sr_p.add_argument("--limit", type=int, default=24, help="Maximum number of results to return")

    return parser.parse_args()


async def do_test(args):
    try:
        api_id = int(str(args.api_id).strip())
        api_hash = str(args.api_hash).strip()
        session_str = str(args.session).strip()

        client = TelegramClient(StringSession(session_str), api_id, api_hash)
        await client.connect()
        if not await client.is_user_authorized():
            await client.disconnect()
            print(json.dumps({
                "ok": False,
                "error": "Session 已失效或未完成账号授权"
            }), flush=True)
            sys.exit(1)

        me = await client.get_me()
        await client.disconnect()
        print(json.dumps({
            "ok": True,
            "user": {
                "id": me.id,
                "first_name": me.first_name or "",
                "last_name": me.last_name or "",
                "username": me.username or "",
                "phone": me.phone or ""
            }
        }), flush=True)
    except Exception as e:
        print(json.dumps({
            "ok": False,
            "error": f"测试连接失败: {str(e)}"
        }), flush=True)
        sys.exit(1)


async def do_send_code(args):
    try:
        api_id = int(str(args.api_id).strip())
        api_hash = str(args.api_hash).strip()
        phone = str(args.phone).strip()

        client = TelegramClient(StringSession(""), api_id, api_hash)
        await client.connect()
        result = await client.send_code_request(phone)
        session_str = client.session.save()
        await client.disconnect()

        print(json.dumps({
            "ok": True,
            "phone_code_hash": result.phone_code_hash,
            "session": session_str
        }), flush=True)
    except Exception as e:
        print(json.dumps({
            "ok": False,
            "error": f"发送验证码失败: {str(e)}"
        }), flush=True)
        sys.exit(1)


async def do_sign_in(args):
    try:
        api_id = int(str(args.api_id).strip())
        api_hash = str(args.api_hash).strip()
        phone = str(args.phone).strip()
        code = str(args.code).strip()
        phone_code_hash = str(args.phone_code_hash).strip()
        session_str = str(args.session).strip()
        password = args.password

        client = TelegramClient(StringSession(session_str), api_id, api_hash)
        await client.connect()

        try:
            await client.sign_in(phone=phone, code=code, phone_code_hash=phone_code_hash)
        except errors.SessionPasswordNeededError:
            if password:
                await client.sign_in(password=password)
            else:
                updated_session = client.session.save()
                await client.disconnect()
                print(json.dumps({
                    "ok": False,
                    "needs_password": True,
                    "session": updated_session,
                    "error": "该账号开启了两步验证，请输入两步验证密码 (2FA)"
                }), flush=True)
                return

        me = await client.get_me()
        final_session = client.session.save()
        await client.disconnect()

        print(json.dumps({
            "ok": True,
            "session": final_session,
            "user": {
                "id": me.id,
                "first_name": me.first_name or "",
                "last_name": me.last_name or "",
                "username": me.username or "",
                "phone": me.phone or ""
            }
        }), flush=True)
    except Exception as e:
        print(json.dumps({
            "ok": False,
            "error": f"登录失败: {str(e)}"
        }), flush=True)
        sys.exit(1)


async def resolve_channel(client, channel_input):
    if not re.fullmatch(r"-?[0-9]+", channel_input):
        return await client.get_input_entity(channel_input)

    channel_id = int(channel_input)
    if channel_id > 0:
        channel_id = utils.get_peer_id(types.PeerChannel(channel_id))

    try:
        return await client.get_input_entity(channel_id)
    except ValueError as error:
        # Each download starts a fresh StringSession without a persisted entity cache.
        async for dialog in client.iter_dialogs():
            if dialog.id == channel_id:
                return dialog.input_entity

        raise ValueError(
            "当前 MTProto 登录账号的会话列表中找不到该频道/群组。"
            "请用同一账号确认已加入且能打开原消息；公开频道可发送 t.me/用户名/消息ID 格式的链接。"
        ) from error


def is_video_msg(m):
    if not m or not getattr(m, "media", None):
        return False
    if getattr(m, "video", None):
        return True
    if getattr(m, "document", None):
        mime = (getattr(getattr(m, "file", None), "mime_type", "") or "").lower()
        name = (getattr(getattr(m, "file", None), "name", "") or "").lower()
        if mime.startswith("video/") or name.endswith((".mp4", ".mkv", ".mov", ".webm", ".avi", ".ts", ".flv")):
            return True
    return False


def is_photo_msg(m):
    if not m or not getattr(m, "media", None):
        return False
    if getattr(m, "photo", None):
        return True
    if getattr(m, "document", None):
        mime = (getattr(getattr(m, "file", None), "mime_type", "") or "").lower()
        name = (getattr(getattr(m, "file", None), "name", "") or "").lower()
        if mime.startswith("image/") or name.endswith((".jpg", ".jpeg", ".png", ".webp", ".bmp", ".gif", ".heic")):
            return True
    return False


async def do_download(args):
    try:
        api_id = int(str(args.api_id).strip())
        api_hash = str(args.api_hash).strip()
        session_str = str(args.session).strip()
        channel_input = str(args.channel).strip()
        msg_id = int(args.msg_id)
        out_dir = os.path.abspath(args.out_dir)
        os.makedirs(out_dir, exist_ok=True)

        client = TelegramClient(StringSession(session_str), api_id, api_hash)
        await client.connect()
        if not await client.is_user_authorized():
            await client.disconnect()
            print(json.dumps({
                "type": "error",
                "message": "MTProto 客户端 Session 已失效或未授权"
            }), flush=True)
            sys.exit(1)

        try:
            entity = await resolve_channel(client, channel_input)
        except Exception as e:
            await client.disconnect()
            print(json.dumps({
                "type": "error",
                "message": f"无法获取频道/群组 [{channel_input}]: {str(e)}"
            }), flush=True)
            sys.exit(1)

        try:
            msg = await client.get_messages(entity, ids=msg_id)
        except Exception as e:
            await client.disconnect()
            print(json.dumps({
                "type": "error",
                "message": f"无法读取消息 [ID: {msg_id}]: {str(e)}"
            }), flush=True)
            sys.exit(1)

        if not msg:
            await client.disconnect()
            print(json.dumps({
                "type": "error",
                "message": f"消息不存在或已被删除 [ID: {msg_id}]"
            }), flush=True)
            sys.exit(1)

        # 1. 检查帖子本身是否为媒体或相册 (Media Group / Album)
        post_media_msgs = []
        grouped_id = getattr(msg, "grouped_id", None)
        if grouped_id:
            try:
                candidate_ids = list(range(max(1, msg_id - 10), msg_id + 11))
                surrounding = await client.get_messages(entity, ids=candidate_ids)
                post_media_msgs = [
                    m for m in surrounding
                    if m and getattr(m, "grouped_id", None) == grouped_id and getattr(m, "media", None)
                ]
            except Exception:
                post_media_msgs = []

        if not post_media_msgs and getattr(msg, "media", None):
            post_media_msgs = [msg]

        post_media_msgs.sort(key=lambda x: x.id)

        # 2. 检查关联讨论组 / 评论区 (Discussion Group / Comments) 中的媒体（视频与图片）
        comment_video_msgs = []
        comment_photo_msgs = []
        try:
            discussion = await client(functions.messages.GetDiscussionMessageRequest(
                peer=entity,
                msg_id=msg_id
            ))
            if discussion and discussion.messages and discussion.chats:
                discussion_group = discussion.chats[0]
                # 兼容单条消息与相册媒体组 (Album)：
                # 当频道消息为媒体组时，discussion.messages 会包含该组所有转发消息（ID 倒序排列）。
                # Telegram 仅在承载回复树的根节点（带有 replies 属性且 replies.replies > 0 的消息，通常是 ID 最小的首条消息）上挂载评论。
                # 优先挑选明确带有回复计数的消息，其次按 ID 正序尝试，避免对非 Thread 根节点调用引发 MsgIdInvalidError。
                candidates = []
                for m in discussion.messages:
                    if getattr(m, "replies", None) and getattr(m.replies, "replies", 0) > 0:
                        candidates.append(m)
                if not candidates:
                    for m in discussion.messages:
                        if getattr(m, "replies", None) is not None:
                            candidates.append(m)
                for m in sorted(discussion.messages, key=lambda x: x.id):
                    if m not in candidates:
                        candidates.append(m)

                replies = []
                for cand in candidates:
                    try:
                        res = await client.get_messages(discussion_group, reply_to=cand.id, limit=300)
                        if res:
                            replies = res
                            break
                    except Exception:
                        continue

                for r in replies:
                    if not r or not getattr(r, "media", None):
                        continue
                    if is_video_msg(r):
                        comment_video_msgs.append(r)
                    elif is_photo_msg(r):
                        comment_photo_msgs.append(r)
        except Exception:
            comment_video_msgs = []
            comment_photo_msgs = []

        # 按消息编号正序排列（保证多集视频/多张图片按自然发送顺序排列）
        comment_video_msgs.sort(key=lambda x: x.id)
        comment_photo_msgs.sort(key=lambda x: x.id)

        # 3. 确定最终下载的目标消息列表 targets
        post_videos = [m for m in post_media_msgs if is_video_msg(m)]
        post_photos = [m for m in post_media_msgs if is_photo_msg(m)]

        targets = []
        if comment_video_msgs or comment_photo_msgs:
            # 优先将所有视频排在前面，图片排在后面（保证存在视频时，首个文件必定为视频，作为主视频）
            all_videos = post_videos + comment_video_msgs
            all_photos = post_photos + comment_photo_msgs
            targets = all_videos + all_photos
        else:
            targets = list(post_media_msgs)

        if not targets:
            await client.disconnect()
            print(json.dumps({
                "type": "error",
                "message": f"消息 [ID: {msg_id}] 及其留言评论区均不包含视频或图片等媒体内容"
            }), flush=True)
            sys.exit(1)

        # 提取标题和标签（优先从主消息提取，主消息通常包含完整的标题介绍和 #标签）
        caption = ""
        for m in [msg] + post_media_msgs + comment_video_msgs + comment_photo_msgs:
            if m:
                c = getattr(m, "message", None) or getattr(m, "text", None) or ""
                if c.strip():
                    caption = c.strip()
                    break

        title = ""
        for line in caption.split("\n"):
            line = line.strip()
            if line:
                title = line
                break

        tags = []
        if caption:
            tags = re.findall(r'#([\w\u4e00-\u9fa5]+)', caption)

        if not title:
            title = f"Telegram-{args.channel}-{args.msg_id}"

        downloaded_files = []
        total_items = len(targets)

        for idx, m in enumerate(targets):
            is_photo = False
            if getattr(m, "photo", None):
                is_photo = True

            file_name = None
            file_size = 0
            mime_type = "image/jpeg" if is_photo else "video/mp4"

            if hasattr(m, "file") and m.file:
                if m.file.name:
                    file_name = m.file.name
                if m.file.size:
                    file_size = m.file.size
                if m.file.mime_type:
                    mime_type = m.file.mime_type
                    if mime_type.startswith("image/"):
                        is_photo = True

            if not file_name:
                ext = ".jpg" if is_photo else ".mp4"
                if mime_type:
                    guessed_ext = mimetypes.guess_extension(mime_type)
                    if guessed_ext:
                        ext = guessed_ext
                        if ext == ".jpe":
                            ext = ".jpg"
                file_name = f"tg_{args.channel}_{m.id}{ext}"

            if args.max_size > 0 and file_size > args.max_size:
                continue

            clean_name = re.sub(r'[\\/*?:"<>|]', '_', file_name).strip()
            if not clean_name:
                clean_name = f"tg_{args.channel}_{m.id}.mp4"
            target_path = os.path.join(out_dir, f"{m.id}_{clean_name}")

            last_report_time = 0.0
            last_report_bytes = 0

            def make_progress_cb(item_idx):
                def cb(current, total):
                    nonlocal last_report_time, last_report_bytes
                    now = time.time()
                    if (total and current >= total) or (now - last_report_time >= 0.5) or (current - last_report_bytes >= 2 * 1024 * 1024):
                        last_report_time = now
                        last_report_bytes = current
                        print(json.dumps({
                            "type": "progress",
                            "bytes": current,
                            "total": total or 0,
                            "item_index": item_idx,
                            "total_items": total_items
                        }), flush=True)
                return cb

            downloaded_path = await client.download_media(
                m,
                file=target_path,
                progress_callback=make_progress_cb(idx + 1)
            )

            if downloaded_path and os.path.exists(downloaded_path):
                actual_size = os.path.getsize(downloaded_path)
                downloaded_files.append({
                    "id": m.id,
                    "path": os.path.abspath(downloaded_path),
                    "filename": clean_name,
                    "size": actual_size,
                    "mime": mime_type,
                    "is_photo": is_photo
                })

        await client.disconnect()

        if not downloaded_files:
            print(json.dumps({
                "type": "error",
                "message": "媒体下载完成但未生成任何有效文件"
            }), flush=True)
            sys.exit(1)

        # 优先选择视频作为 primary；若无视频才选 msg_id 对应文件；最后选第一个
        primary = None
        for f in downloaded_files:
            if not f["is_photo"]:
                primary = f
                break
        if not primary:
            for f in downloaded_files:
                if f["id"] == msg_id:
                    primary = f
                    break
        if not primary:
            primary = downloaded_files[0]

        print(json.dumps({
            "type": "done",
            "path": primary["path"],
            "size": primary["size"],
            "filename": primary["filename"],
            "mime": primary["mime"],
            "is_photo": primary["is_photo"],
            "title": title,
            "tags": tags,
            "files": downloaded_files
        }), flush=True)

    except Exception as e:
        print(json.dumps({
            "type": "error",
            "message": f"下载失败: {str(e)}"
        }), flush=True)
        sys.exit(1)


def inspect_raw_media(m):
    """Inspect a raw Telethon Message returned by SearchGlobalRequest."""
    media = getattr(m, "media", None)
    if not media:
        return None, 0, 0, ""

    if isinstance(media, types.MessageMediaPhoto):
        return "photo", 0, 0, ""

    if isinstance(media, types.MessageMediaDocument) and getattr(media, "document", None):
        doc = media.document
        mime = (getattr(doc, "mime_type", "") or "").lower()
        size = int(getattr(doc, "size", 0) or 0)
        duration = 0
        file_name = ""
        is_video_attr = False
        for attr in (getattr(doc, "attributes", None) or []):
            if isinstance(attr, types.DocumentAttributeVideo):
                is_video_attr = True
                duration = int(getattr(attr, "duration", 0) or 0)
            elif isinstance(attr, types.DocumentAttributeFilename):
                file_name = getattr(attr, "file_name", "") or ""
        lower_name = file_name.lower()
        if is_video_attr or mime.startswith("video/") or lower_name.endswith((".mp4", ".mkv", ".mov", ".webm", ".avi", ".ts", ".flv")):
            return "video", duration, size, file_name
        if mime.startswith("image/") or lower_name.endswith((".jpg", ".jpeg", ".png", ".webp", ".bmp", ".gif")):
            return "photo", 0, size, file_name

    return None, 0, 0, ""


async def do_search(args):
    try:
        api_id = int(str(args.api_id).strip())
        api_hash = str(args.api_hash).strip()
        session_str = str(args.session).strip()
        query = str(args.query).strip()
        mode = str(args.mode or "default").strip()
        limit = max(1, min(48, int(args.limit or 24)))

        if not query:
            print(json.dumps({"ok": False, "error": "搜索关键词不能为空"}), flush=True)
            sys.exit(1)

        client = TelegramClient(StringSession(session_str), api_id, api_hash)
        await client.connect()
        if not await client.is_user_authorized():
            await client.disconnect()
            print(json.dumps({"ok": False, "error": "MTProto 客户端 Session 已失效或未授权"}), flush=True)
            sys.exit(1)

        async def run_global(flt, broadcasts_only, fetch_limit):
            res = await client(functions.messages.SearchGlobalRequest(
                q=query,
                filter=flt,
                min_date=0,
                max_date=0,
                offset_rate=0,
                offset_peer=types.InputPeerEmpty(),
                offset_id=0,
                limit=fetch_limit,
                broadcasts_only=broadcasts_only,
            ))
            chat_map = {c.id: c for c in (res.chats or [])}
            return list(res.messages or []), chat_map

        raw_messages = []
        chats = {}
        if mode == "video":
            msgs, cmap = await run_global(types.InputMessagesFilterVideo(), True, 80)
            raw_messages.extend(msgs)
            chats.update(cmap)
        elif mode == "all":
            msgs, cmap = await run_global(types.InputMessagesFilterPhotoVideo(), False, 80)
            raw_messages.extend(msgs)
            chats.update(cmap)
        else:
            msgs_v, cmap_v = await run_global(types.InputMessagesFilterVideo(), True, 60)
            msgs_pv, cmap_pv = await run_global(types.InputMessagesFilterPhotoVideo(), True, 60)
            raw_messages.extend(msgs_v)
            raw_messages.extend(msgs_pv)
            chats.update(cmap_v)
            chats.update(cmap_pv)

        await client.disconnect()

        tokens = [tok.lower() for tok in query.split() if tok.strip()]
        seen_msg_keys = set()
        grouped_best = {}
        standalone_items = []

        for m in raw_messages:
            if not isinstance(m, types.Message):
                continue
            peer_channel_id = getattr(getattr(m, "peer_id", None), "channel_id", None)
            if not peer_channel_id:
                continue
            ch = chats.get(peer_channel_id)
            if not isinstance(ch, types.Channel):
                continue
            if mode != "all" and not getattr(ch, "broadcast", False):
                continue

            msg_key = (peer_channel_id, m.id)
            if msg_key in seen_msg_keys:
                continue
            seen_msg_keys.add(msg_key)

            media_kind, duration, size, file_name = inspect_raw_media(m)
            if not media_kind:
                continue

            replies = int(getattr(getattr(m, "replies", None), "replies", 0) or 0)
            views = int(getattr(m, "views", 0) or 0)
            kind = media_kind
            if media_kind == "photo" and replies > 0:
                kind = "photo_comments"

            text = (getattr(m, "message", "") or "").strip()
            chat_title = (getattr(ch, "title", "") or "").strip()
            username = (getattr(ch, "username", "") or "").strip()

            haystack = (text + " " + file_name + " " + chat_title).lower()
            exact = all(tok in haystack for tok in tokens) if tokens else True

            # 默认模式优先展示视频帖和带评论帖；纯图片贴仅在精确命中关键词时保留
            if mode == "default" and kind == "photo" and not exact:
                continue

            first_line = ""
            for line in text.splitlines():
                s_line = line.strip()
                if s_line:
                    first_line = s_line
                    break
            if not first_line:
                first_line = file_name or f"{chat_title or '频道'} #{m.id}"
            if len(first_line) > 90:
                first_line = first_line[:89] + "…"

            if username:
                channel_ref = username
                post_url = f"https://t.me/{username}/{m.id}"
                unique_id = f"tg:{username}_{m.id}"
            else:
                channel_ref = f"-100{peer_channel_id}"
                post_url = f"https://t.me/c/{peer_channel_id}/{m.id}"
                unique_id = f"tg:c_{peer_channel_id}_{m.id}"

            date_ts = int(m.date.timestamp()) if getattr(m, "date", None) else 0
            item = {
                "channel": channel_ref,
                "channel_id": f"-100{peer_channel_id}",
                "chat_title": chat_title or username or f"频道 {peer_channel_id}",
                "msg_id": m.id,
                "url": post_url,
                "unique_id": unique_id,
                "kind": kind,
                "duration": duration,
                "size": size,
                "views": views,
                "replies": replies,
                "date": date_ts,
                "title": first_line,
                "caption": text,
                "exact": exact,
            }

            grouped_id = getattr(m, "grouped_id", None)
            if grouped_id:
                gkey = (peer_channel_id, grouped_id)
                prev = grouped_best.get(gkey)
                if not prev:
                    grouped_best[gkey] = item
                else:
                    # 同一相册优先保留有文案或为视频的那条
                    prev_score = (1 if prev["caption"] else 0, 1 if prev["kind"] == "video" else 0, prev["size"])
                    curr_score = (1 if item["caption"] else 0, 1 if item["kind"] == "video" else 0, item["size"])
                    if curr_score > prev_score:
                        grouped_best[gkey] = item
            else:
                standalone_items.append(item)

        merged = standalone_items + list(grouped_best.values())

        def sort_key(it):
            kind_rank = 2 if it["kind"] == "video" else (1 if it["kind"] == "photo_comments" else 0)
            rich_media = 1 if (it["size"] >= 5 * 1024 * 1024 or it["replies"] > 0) else 0
            return (1 if it["exact"] else 0, kind_rank, rich_media, it["date"])

        merged.sort(key=sort_key, reverse=True)
        final_items = []
        for it in merged[:limit]:
            it_out = dict(it)
            it_out.pop("caption", None)
            final_items.append(it_out)

        print(json.dumps({
            "ok": True,
            "query": query,
            "mode": mode,
            "total": len(final_items),
            "items": final_items
        }), flush=True)

    except errors.FloodWaitError as e:
        print(json.dumps({
            "ok": False,
            "error": f"触发 Telegram 频率限制，请 {e.seconds} 秒后重试"
        }), flush=True)
        sys.exit(1)
    except Exception as e:
        print(json.dumps({
            "ok": False,
            "error": f"跨频道搜索失败: {str(e)}"
        }), flush=True)
        sys.exit(1)


def main():
    args = parse_args()
    if args.command == "test":
        asyncio.run(do_test(args))
    elif args.command == "send-code":
        asyncio.run(do_send_code(args))
    elif args.command == "sign-in":
        asyncio.run(do_sign_in(args))
    elif args.command == "download":
        asyncio.run(do_download(args))
    elif args.command == "search":
        asyncio.run(do_search(args))


if __name__ == "__main__":
    main()
