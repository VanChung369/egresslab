import type { MessageKey } from './en';

export const vi: Record<MessageKey, string> = {
  'app.connecting': 'Đang kết nối tới controller…',
  'app.controller': 'Controller {version} · {platform} · {mode}',
  'app.controllerUnavailable': 'Không kết nối được controller',
  'app.language': 'Ngôn ngữ',
  'app.tagline': 'Studio định tuyến và proxy',

  'common.refresh': 'Làm mới',
  'common.empty': '—',
  'common.close': 'Đóng',
  'common.copy': 'Sao chép',
  'common.copied': 'Đã sao chép',
  'common.dismiss': 'Đóng thông báo',
  'common.notifications': 'Thông báo',
  'common.loading': 'Đang tải…',

  'theme.switchToLight': 'Chuyển sang giao diện sáng',
  'theme.switchToDark': 'Chuyển sang giao diện tối',

  'nav.main': 'Điều hướng chính',
  'nav.breadcrumbs': 'Đường dẫn',

  'errors.title': 'Yêu cầu thất bại',
  'errors.DESKTOP_CONTROLLER_UNAVAILABLE': 'Controller của ứng dụng không khả dụng.',
  'errors.DESKTOP_RUNTIME_REQUIRED': 'Trang này cần chạy trong ứng dụng EgressLab.',
  'errors.CONTROLLER_UNREACHABLE': 'Không kết nối được tới controller cục bộ ở 127.0.0.1:8787.',
  'errors.RUNTIME_STATE_UNAVAILABLE': 'Không đọc được cấu hình runtime đã lưu.',
  'errors.IPC_OPERATION_DENIED': 'Thao tác này không được phép trong ứng dụng.',
  'errors.IPC_REPLY_TOO_LARGE': 'Phản hồi vượt quá giới hạn của ứng dụng.',
  'errors.INVALID_RESPONSE': 'Controller trả về dữ liệu sai cấu trúc.',
  'errors.UNKNOWN_ERROR': 'Lỗi không xác định.',

  'runtimes.title': 'Runtime',
  'runtimes.description':
    'Các runtime mà controller này tin cậy và các profile đã gắn với chúng, theo cấu hình đã lưu. Đây là cấu hình, không cho biết runtime hay helper có đang chạy hay không.',
  'runtimes.loadFailed': 'Không đọc được cấu hình runtime',
  'runtimes.loading': 'Đang đọc cấu hình runtime…',

  'runtimes.trusted.title': 'Runtime được tin cậy',
  'runtimes.trusted.empty':
    'Chưa có runtime nào được tin cậy. Lệnh trust-runtime của CLI lab sẽ thêm runtime.',
  'runtimes.trusted.provider': 'Nền tảng',
  'runtimes.trusted.target': 'Đích',
  'runtimes.trusted.id': 'ID runtime',
  'runtimes.trusted.helperKey': 'Khóa helper',
  'runtimes.trusted.trustedAt': 'Tin cậy lúc',

  'runtimes.bindings.title': 'Profile đã gắn',
  'runtimes.bindings.note':
    'Namespace của lab và epoch của helper chỉ còn đúng khi helper đó đang chạy.',
  'runtimes.bindings.empty': 'Chưa có profile nào gắn với runtime.',
  'runtimes.bindings.namesUnavailable': 'Không lấy được tên profile',
  'runtimes.bindings.profile': 'Profile',
  'runtimes.bindings.runtime': 'Runtime',
  'runtimes.bindings.namespace': 'Namespace của lab',
  'runtimes.bindings.helperEpoch': 'Epoch của helper',
  'runtimes.bindings.updatedAt': 'Cập nhật lúc'
};
