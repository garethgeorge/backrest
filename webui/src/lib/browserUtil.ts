import { alerts, formatErrorAlert } from "../components/common/Alerts";
import * as m from "../paraglide/messages";

export const isMobile = () => {
  // check if window is narrow
  if (window.innerWidth <= 768) {
    return true;
  }
  // check if user agent is mobile
  return /Android|webOS|iPhone|iPad|iPod|BlackBerry|IEMobile|Opera Mini/i.test(
    navigator.userAgent,
  );
};

export const triggerDownload = (url: string): void => {
  const link = document.createElement("a");
  link.href = url;
  link.download = "";
  link.rel = "noopener noreferrer";
  link.style.display = "none";
  document.body.appendChild(link);
  link.click();
  link.remove();
};

export const copyToClipboard = async (text: string): Promise<boolean> => {
  if (!navigator.clipboard?.writeText) {
    alerts.error(m.add_repo_modal_clipboard_failed());
    return false;
  }
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch (e: any) {
    alerts.error(formatErrorAlert(e, m.add_repo_modal_clipboard_failed()));
    return false;
  }
};
