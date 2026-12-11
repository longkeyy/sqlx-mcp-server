// The icons of the management UI, one per meaning, so the same thing looks the
// same everywhere.
//
// Every icon here is decoration. The control it sits in carries the name: the
// aria-label of an IconButton, or the text beside the icon. antd's icons name
// themselves ("file"), and inside a labelled control that name would be added
// to the control's own ("file File"), so they are hidden from assistive
// technology.
import React from "react";
import {
  ApartmentOutlined,
  ApiOutlined,
  CheckCircleFilled,
  CloseCircleFilled,
  CloudServerOutlined,
  CodeOutlined,
  ConsoleSqlOutlined,
  DatabaseOutlined,
  DeleteOutlined,
  DownOutlined,
  EditOutlined,
  EyeOutlined,
  FileOutlined,
  GlobalOutlined,
  KeyOutlined,
  LinkOutlined,
  LockOutlined,
  LoginOutlined,
  LogoutOutlined,
  MinusCircleOutlined,
  NumberOutlined,
  PlusOutlined,
  ReloadOutlined,
  RightOutlined,
  SaveOutlined,
  SettingOutlined,
  StarFilled,
  StarOutlined,
  TableOutlined,
  ThunderboltOutlined,
  UserOutlined,
  WarningOutlined,
} from "@ant-design/icons";

// decorative returns the icon as a component that hides itself from assistive
// technology and carries the given class, which style.css colors.
function decorative(Icon, className) {
  return function DecorativeIcon(props) {
    return <Icon aria-hidden="true" className={className} {...props} />;
  };
}

// withIcon puts an icon before a title; the icon is decoration, so the title's
// name is still its words.
export const withIcon = (icon, text) => (
  <>
    {icon} {text}
  </>
);

// The name of the product, and the pages with what they list.
export const BrandIcon = decorative(ConsoleSqlOutlined);
export const InstanceIcon = decorative(DatabaseOutlined);
export const TokenIcon = decorative(KeyOutlined);

// Actions.
export const SignInIcon = decorative(LoginOutlined);
export const SignOutIcon = decorative(LogoutOutlined);
export const AddIcon = decorative(PlusOutlined);
export const SaveIcon = decorative(SaveOutlined);
export const TestIcon = decorative(ApiOutlined);
export const BrowseIcon = decorative(TableOutlined);
export const EditIcon = decorative(EditOutlined);
export const DeleteIcon = decorative(DeleteOutlined);
export const NextIcon = decorative(RightOutlined);
export const MoreIcon = decorative(DownOutlined);
export const SettingsIcon = decorative(SettingOutlined);
export const RetryIcon = decorative(ReloadOutlined);
export const DefaultIcon = decorative(StarOutlined);
export const IsDefaultIcon = decorative(StarFilled, "icon-default");

// Connection state: the shape differs as well as the color, so no one has to
// tell green from red.
const OkIcon = decorative(CheckCircleFilled, "icon-ok");
const ErrorIcon = decorative(CloseCircleFilled, "icon-error");
const UnknownIcon = decorative(MinusCircleOutlined, "icon-unknown");
const statusIcons = { ok: OkIcon, error: ErrorIcon, unknown: UnknownIcon };

// StatusIcon is the icon for a kind from statusView.
export function StatusIcon({ kind }) {
  const Icon = statusIcons[kind] ?? UnknownIcon;
  return <Icon />;
}

// What a listed object is.
const TableIcon = decorative(TableOutlined);
const ViewIcon = decorative(EyeOutlined);
const GroupIcon = decorative(ApartmentOutlined);

// ObjectIcon is the icon for an entry of the schema listing: a group of
// tables that look like shards, a view, or a table.
export function ObjectIcon({ kind, type }) {
  if (kind === "table_group") return <GroupIcon />;
  if (type === "view") return <ViewIcon />;
  return <TableIcon />;
}

// What a token may do and reach.
export const ReadOnlyIcon = decorative(EyeOutlined);
export const WritesIcon = decorative(EditOutlined, "icon-writes");
export const AllInstancesIcon = decorative(GlobalOutlined);
const NoInstancesIcon = decorative(WarningOutlined);
export const ConfigIcon = decorative(CodeOutlined);

// ScopeIcon is the icon for a tag from scopeTags: every instance, none, or one.
export function ScopeIcon({ kind }) {
  if (kind === "all") return <AllInstancesIcon />;
  if (kind === "none") return <NoInstancesIcon />;
  return <InstanceIcon />;
}

// The fields of a connection, as input prefixes. PasswordIcon is also the
// admin password of the UI itself: the same meaning, the same icon.
export const HostIcon = decorative(CloudServerOutlined);
export const PortIcon = decorative(NumberOutlined);
export const UserIcon = decorative(UserOutlined);
export const PasswordIcon = decorative(LockOutlined);
export const DatabaseIcon = decorative(DatabaseOutlined);
export const PathIcon = decorative(FileOutlined);
export const AddressIcon = decorative(LinkOutlined);

// How a SQLite database is kept.
export const MemoryIcon = decorative(ThunderboltOutlined);
export const FileIcon = decorative(FileOutlined);
